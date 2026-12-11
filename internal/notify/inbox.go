package notify

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"bcgame/internal/api"
)

var inboxIdentifierRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// InboxMessage is a persisted in-app message as seen by its recipient. It is
// the read-side counterpart of the rendered Message the dispatch pipeline
// sends: the pipeline type carries delivery fields and no storage state, so the
// two are kept separate.
type InboxMessage struct {
	ID           string     `json:"id"`
	Topic        string     `json:"topic"`
	TemplateCode string     `json:"template_code"`
	Subject      string     `json:"subject"`
	Body         string     `json:"body"`
	Locale       string     `json:"locale"`
	ReadAt       *time.Time `json:"read_at"`
	CreatedAt    time.Time  `json:"created_at"`
}

// Inbox serves the recipient-facing read API over inapp_messages. Tenant and
// user are always taken from the server-injected identity, never from the
// request, so every statement is scoped to the caller's own rows.
type Inbox struct {
	pool     *pgxpool.Pool
	schema   string
	messages string
}

// NewInbox validates the schema identifier and returns a ready inbox.
func NewInbox(pool *pgxpool.Pool, schema string) (*Inbox, error) {
	if pool == nil {
		return nil, fmt.Errorf("notify: nil pool")
	}
	if len(schema) > 63 || !inboxIdentifierRE.MatchString(schema) {
		return nil, fmt.Errorf("notify: invalid schema identifier %q", schema)
	}
	return &Inbox{
		pool:     pool,
		schema:   schema,
		messages: pgx.Identifier{schema}.Sanitize() + ".inapp_messages",
	}, nil
}

// RouteRegistrar registers one HTTP handler and decides how it is wrapped
// (authentication, rate limiting, and so on). Production callers supply a
// registrar that mounts routes behind their session middleware; standalone
// callers can use a bare mux registrar.
type RouteRegistrar func(method, pattern string, h http.HandlerFunc)

// RegisterRoutesWith mounts the inbox read endpoints through register. Every
// handler resolves tenant and user from the request context, so a caller
// serving untrusted clients must supply a registrar that authenticates first.
func (i *Inbox) RegisterRoutesWith(register RouteRegistrar) {
	register(http.MethodGet, "/v1/messages", i.list)
	register(http.MethodGet, "/v1/messages/unread-count", i.unreadCount)
	register(http.MethodPost, "/v1/messages/{id}/read", i.markRead)
	register(http.MethodPost, "/v1/messages/read-all", i.markAllRead)
	register(http.MethodDelete, "/v1/messages/{id}", i.softDelete)
}

// RegisterRoutes mounts the inbox read endpoints on a bare mux. It is intended
// for tests that inject identity directly; gateway wiring uses
// RegisterRoutesWith so the routes sit behind its authentication chain.
func (i *Inbox) RegisterRoutes(mux *http.ServeMux) {
	i.RegisterRoutesWith(func(method, pattern string, h http.HandlerFunc) {
		mux.HandleFunc(method+" "+pattern, h)
	})
}

// identity resolves the caller, answering 401 when the auth middleware did not
// inject a complete tenant/user pair.
func (i *Inbox) identity(w http.ResponseWriter, r *http.Request) (api.Identity, bool) {
	id, ok := api.IdentityFromContext(r.Context())
	if !ok || id.TenantID == "" || id.UserID == "" {
		api.WriteError(w, r, http.StatusUnauthorized, "AUTH_REQUIRED", "login required")
		return api.Identity{}, false
	}
	return id, true
}

// list returns the newest undeleted messages of the caller, keyset paginated on
// (created_at, id) descending.
func (i *Inbox) list(w http.ResponseWriter, r *http.Request) {
	id, ok := i.identity(w, r)
	if !ok {
		return
	}
	const defaultLimit, maxLimit = 100, 500
	limit := defaultLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > maxLimit {
			api.WriteError(w, r, http.StatusUnprocessableEntity, "MSG_INVALID_LIMIT",
				"limit must be 1..500")
			return
		}
		limit = parsed
	}
	query := `SELECT id, topic, template_code, subject, body, locale, read_at, created_at
		FROM ` + i.messages + ` WHERE tenant_id=$1 AND user_id=$2 AND deleted_at IS NULL`
	args := []any{id.TenantID, id.UserID}
	if r.URL.Query().Get("unread") == "true" {
		query += ` AND read_at IS NULL`
	}
	if cursor := r.URL.Query().Get("cursor"); cursor != "" {
		createdAt, cursorID, err := decodeInboxCursor(cursor)
		if err != nil {
			api.WriteError(w, r, http.StatusUnprocessableEntity, "MSG_INVALID_CURSOR", "invalid cursor")
			return
		}
		query += ` AND (created_at, id) < ($3, $4)`
		args = append(args, createdAt, cursorID)
	}
	query += ` ORDER BY created_at DESC, id DESC LIMIT $` + strconv.Itoa(len(args)+1)
	args = append(args, limit+1)
	rows, err := i.pool.Query(r.Context(), query, args...)
	if err != nil {
		api.WriteError(w, r, http.StatusInternalServerError, "MSG_QUERY_FAILED", "query failed")
		return
	}
	defer rows.Close()
	var messages []InboxMessage
	for rows.Next() {
		var m InboxMessage
		if err := rows.Scan(&m.ID, &m.Topic, &m.TemplateCode, &m.Subject, &m.Body,
			&m.Locale, &m.ReadAt, &m.CreatedAt); err != nil {
			api.WriteError(w, r, http.StatusInternalServerError, "MSG_QUERY_FAILED", "scan failed")
			return
		}
		messages = append(messages, normalizeInboxMessage(m))
	}
	if err := rows.Err(); err != nil {
		api.WriteError(w, r, http.StatusInternalServerError, "MSG_QUERY_FAILED", "rows failed")
		return
	}
	hasMore := len(messages) > limit
	if hasMore {
		messages = messages[:limit]
	}
	next := ""
	if hasMore && len(messages) > 0 {
		last := messages[len(messages)-1]
		next = encodeInboxCursor(last.CreatedAt, last.ID)
	}
	if messages == nil {
		messages = []InboxMessage{}
	}
	api.WritePage(w, r, messages, next, hasMore)
}

// unreadCount reports how many undeleted messages the caller has not opened.
func (i *Inbox) unreadCount(w http.ResponseWriter, r *http.Request) {
	id, ok := i.identity(w, r)
	if !ok {
		return
	}
	var count int
	if err := i.pool.QueryRow(r.Context(), `SELECT count(*) FROM `+i.messages+`
		WHERE tenant_id=$1 AND user_id=$2 AND deleted_at IS NULL AND read_at IS NULL`,
		id.TenantID, id.UserID).Scan(&count); err != nil {
		api.WriteError(w, r, http.StatusInternalServerError, "MSG_QUERY_FAILED", "count failed")
		return
	}
	api.WriteData(w, r, http.StatusOK, map[string]int{"unread": count})
}

// markRead opens one message. It is idempotent: a message the caller already
// read answers 204 without moving the original read_at, and only the owner of
// (tenant, user) can reach a row at all, so a foreign id is a 404.
func (i *Inbox) markRead(w http.ResponseWriter, r *http.Request) {
	id, ok := i.identity(w, r)
	if !ok {
		return
	}
	messageID := r.PathValue("id")
	tag, err := i.pool.Exec(r.Context(), `UPDATE `+i.messages+` SET read_at=now()
		WHERE id=$1 AND tenant_id=$2 AND user_id=$3 AND deleted_at IS NULL AND read_at IS NULL`,
		messageID, id.TenantID, id.UserID)
	if err != nil {
		api.WriteError(w, r, http.StatusInternalServerError, "MSG_UPDATE_FAILED", "update failed")
		return
	}
	if tag.RowsAffected() == 0 {
		var exists bool
		if err := i.pool.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM `+i.messages+`
			WHERE id=$1 AND tenant_id=$2 AND user_id=$3 AND deleted_at IS NULL)`,
			messageID, id.TenantID, id.UserID).Scan(&exists); err == nil && exists {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		api.WriteError(w, r, http.StatusNotFound, "MSG_NOT_FOUND", "message not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// markAllRead reads every unread message of the caller in one statement.
func (i *Inbox) markAllRead(w http.ResponseWriter, r *http.Request) {
	id, ok := i.identity(w, r)
	if !ok {
		return
	}
	if _, err := i.pool.Exec(r.Context(), `UPDATE `+i.messages+` SET read_at=now()
		WHERE tenant_id=$1 AND user_id=$2 AND deleted_at IS NULL AND read_at IS NULL`,
		id.TenantID, id.UserID); err != nil {
		api.WriteError(w, r, http.StatusInternalServerError, "MSG_UPDATE_FAILED", "update failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// softDelete hides a message by stamping deleted_at; the row stays for audit.
func (i *Inbox) softDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := i.identity(w, r)
	if !ok {
		return
	}
	tag, err := i.pool.Exec(r.Context(), `UPDATE `+i.messages+` SET deleted_at=now()
		WHERE id=$1 AND tenant_id=$2 AND user_id=$3 AND deleted_at IS NULL`,
		r.PathValue("id"), id.TenantID, id.UserID)
	if err != nil {
		api.WriteError(w, r, http.StatusInternalServerError, "MSG_UPDATE_FAILED", "update failed")
		return
	}
	if tag.RowsAffected() == 0 {
		api.WriteError(w, r, http.StatusNotFound, "MSG_NOT_FOUND", "message not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// normalizeInboxMessage returns timestamps in UTC for the wire envelope.
func normalizeInboxMessage(m InboxMessage) InboxMessage {
	m.CreatedAt = m.CreatedAt.UTC()
	if m.ReadAt != nil {
		utc := m.ReadAt.UTC()
		m.ReadAt = &utc
	}
	return m
}

// encodeInboxCursor builds the opaque (created_at, id) keyset marker. The id is
// generated, never caller supplied, so a plain separator is enough.
func encodeInboxCursor(createdAt time.Time, id string) string {
	return createdAt.UTC().Format(time.RFC3339Nano) + "_" + id
}

// decodeInboxCursor splits a marker back into its timestamp and id.
func decodeInboxCursor(raw string) (time.Time, string, error) {
	if len(raw) > 128 {
		return time.Time{}, "", errors.New("notify: cursor too long")
	}
	separator := -1
	for k := 0; k < len(raw); k++ {
		if raw[k] == '_' {
			separator = k
			break
		}
	}
	if separator <= 0 || separator == len(raw)-1 {
		return time.Time{}, "", errors.New("notify: invalid cursor")
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw[:separator])
	if err != nil {
		return time.Time{}, "", err
	}
	return parsed.UTC(), raw[separator+1:], nil
}
