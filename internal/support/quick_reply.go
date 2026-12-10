package support

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
)

var (
	quickReplyVariableRE       = regexp.MustCompile(`\{\{([A-Za-z_][A-Za-z0-9_]*)\}\}`)
	allowedQuickReplyVariables = map[string]bool{"nickname": true, "order_no": true}
)

func (s *Store) createQuickReplyHandler(w http.ResponseWriter, r *http.Request) {
	tenantID := sessionScopeTenant(r)
	if tenantID == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "identity required")
		return
	}
	var req QuickReply
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	reply, err := s.CreateQuickReply(r.Context(), tenantID, req.ID, req.Title, req.Body, req.Variables, req.SortOrder)
	if errors.Is(err, errInvalidInput) {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if err != nil {
		s.databaseError(w, "create quick reply", err)
		return
	}
	writeJSON(w, http.StatusCreated, reply)
}

func (s *Store) listQuickRepliesHandler(w http.ResponseWriter, r *http.Request) {
	tenantID := sessionScopeTenant(r)
	if tenantID == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "identity required")
		return
	}
	replies, err := s.ListQuickReplies(r.Context(), tenantID)
	if err != nil {
		s.databaseError(w, "list quick replies", err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Items []QuickReply `json:"items"`
	}{Items: replies})
}

func (s *Store) renderQuickReplyHandler(w http.ResponseWriter, r *http.Request) {
	tenantID := sessionScopeTenant(r)
	if tenantID == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "identity required")
		return
	}
	var req struct {
		Variables map[string]string `json:"variables"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	reply, err := s.QuickReply(r.Context(), tenantID, r.PathValue("id"))
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, ErrSessionNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "quick reply not found")
		return
	}
	if err != nil {
		s.databaseError(w, "get quick reply", err)
		return
	}
	text, missing := RenderQuickReply(reply.Body, req.Variables)
	if len(missing) > 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"error": map[string]any{
				"code":              "missing_variables",
				"message":           "required variables are missing",
				"missing_variables": missing,
			},
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"text": text, "reply": reply})
}

// CreateQuickReply stores a canned response with a verified variable whitelist.
func (s *Store) CreateQuickReply(ctx context.Context, tenantID, id, title, body string, variables []string, sortOrder int) (*QuickReply, error) {
	if tenantID == "" || id == "" || strings.TrimSpace(title) == "" || strings.TrimSpace(body) == "" {
		return nil, errInvalidInput
	}
	seen := make(map[string]bool, len(variables))
	for _, variable := range variables {
		if !allowedQuickReplyVariables[variable] {
			return nil, errInvalidInput
		}
		seen[variable] = true
	}
	for _, match := range quickReplyVariableRE.FindAllStringSubmatch(body, -1) {
		if !allowedQuickReplyVariables[match[1]] {
			return nil, errInvalidInput
		}
		seen[match[1]] = true
	}
	whitelist := make([]string, 0, len(seen))
	for variable := range seen {
		whitelist = append(whitelist, variable)
	}
	reply := &QuickReply{ID: id, TenantID: tenantID, Title: title, Body: body, Variables: whitelist, SortOrder: sortOrder}
	err := s.exec(ctx, `INSERT INTO `+s.table("support_quick_replies")+`
		(id, tenant_id, title, body, variables, sort_order) VALUES ($1, $2, $3, $4, $5, $6)`,
		id, tenantID, title, body, whitelist, sortOrder)
	if err != nil {
		return nil, err
	}
	return reply, nil
}

// QuickReply loads one reply scoped by tenant.
func (s *Store) QuickReply(ctx context.Context, tenantID, id string) (*QuickReply, error) {
	var reply QuickReply
	var variables []string
	err := s.pool.QueryRow(ctx, `SELECT id, tenant_id, title, body, variables, sort_order
		FROM `+s.table("support_quick_replies")+` WHERE tenant_id = $1 AND id = $2`, tenantID, id).Scan(
		&reply.ID, &reply.TenantID, &reply.Title, &reply.Body, &variables, &reply.SortOrder)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrSessionNotFound
	}
	if err != nil {
		return nil, err
	}
	reply.Variables = variables
	return &reply, nil
}

// ListQuickReplies returns tenant-scoped canned responses in display order.
func (s *Store) ListQuickReplies(ctx context.Context, tenantID string) ([]QuickReply, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, tenant_id, title, body, variables, sort_order
		FROM `+s.table("support_quick_replies")+` WHERE tenant_id = $1 ORDER BY sort_order, id`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	replies := make([]QuickReply, 0)
	for rows.Next() {
		var reply QuickReply
		var variables []string
		if err := rows.Scan(&reply.ID, &reply.TenantID, &reply.Title, &reply.Body, &variables, &reply.SortOrder); err != nil {
			return nil, err
		}
		reply.Variables = variables
		replies = append(replies, reply)
	}
	return replies, rows.Err()
}

// RenderQuickReply replaces known variables and reports any missing ones.
func RenderQuickReply(body string, values map[string]string) (string, []string) {
	missing := make([]string, 0)
	seen := map[string]bool{}
	text := quickReplyVariableRE.ReplaceAllStringFunc(body, func(match string) string {
		variable := quickReplyVariableRE.FindStringSubmatch(match)[1]
		value, ok := values[variable]
		if !ok || value == "" {
			if !seen[variable] {
				seen[variable] = true
				missing = append(missing, variable)
			}
			return match
		}
		return value
	})
	return text, missing
}
