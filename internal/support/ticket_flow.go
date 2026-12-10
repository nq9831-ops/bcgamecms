package support

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"
)

// RegisterRoutes registers all W61 user-facing endpoints. The legacy admin
// route table is registered separately by Store.RegisterRoutes.
func (u *UserService) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/support/tickets", u.handleCreateTicket)
	mux.HandleFunc("GET /v1/support/tickets", u.handleListTickets)
	mux.HandleFunc("GET /v1/support/tickets/{id}", u.handleGetTicket)
	mux.HandleFunc("POST /v1/support/tickets/{id}/messages", u.handleAppendMessage)
	mux.HandleFunc("POST /v1/support/tickets/{id}/reopen", u.handleReopenTicket)
	mux.HandleFunc("GET /v1/faq", u.handleSearchFAQ)
	mux.HandleFunc("POST /v1/support/bot/query", u.handleBotQuery)
	mux.HandleFunc("POST /v1/support/bot/handoff", u.handleBotHandoff)
}

type userTicketRequest struct {
	TenantID    string `json:"tenant_id"`
	UserID      string `json:"user_id"`
	Type        string `json:"type"`
	Priority    *int   `json:"priority"`
	Subject     string `json:"subject"`
	Description string `json:"description"`
	RelatedType string `json:"related_type"`
	RelatedID   string `json:"related_id"`
	SkillGroup  string `json:"skill_group"`
	Locale      string `json:"locale"`
}

func (u *UserService) handleCreateTicket(w http.ResponseWriter, r *http.Request) {
	identity, ok := requireIdentity(w, r)
	if !ok {
		return
	}
	var req userTicketRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	priority := PriorityP2
	if req.Priority != nil {
		priority = *req.Priority
	}
	detail, err := u.CreateTicket(r.Context(), identity.TenantID, identity.UserID, TicketInput{
		Type: req.Type, Priority: priority, Subject: req.Subject, Description: req.Description,
		RelatedType: req.RelatedType, RelatedID: req.RelatedID, SkillGroup: req.SkillGroup, Locale: req.Locale,
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, detail)
}

func (u *UserService) handleListTickets(w http.ResponseWriter, r *http.Request) {
	identity, ok := requireIdentity(w, r)
	if !ok {
		return
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 200 {
			writeError(w, http.StatusBadRequest, "invalid_request", "limit must be between 1 and 200")
			return
		}
		limit = parsed
	}
	page, err := u.ListUserTickets(r.Context(), identity.TenantID, identity.UserID, limit, r.URL.Query().Get("cursor"))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (u *UserService) handleGetTicket(w http.ResponseWriter, r *http.Request) {
	identity, ok := requireIdentity(w, r)
	if !ok {
		return
	}
	detail, err := u.GetUserTicket(r.Context(), identity.TenantID, identity.UserID, r.PathValue("id"))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	if err := u.recordAccess(r.Context(), identity.TenantID, identity.UserID, "ticket_view", "ticket", detail.ID, nil); err != nil {
		slog.Error("support W61: record ticket view failed", "error", err)
	}
	writeJSON(w, http.StatusOK, detail)
}

type userMessageRequest struct {
	Body       string `json:"body"`
	SenderType *int   `json:"sender_type"`
	SenderID   string `json:"sender_id"`
	IsInternal bool   `json:"is_internal"`
}

func (u *UserService) handleAppendMessage(w http.ResponseWriter, r *http.Request) {
	identity, ok := requireIdentity(w, r)
	if !ok {
		return
	}
	var req userMessageRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	msg, err := u.AppendUserMessage(r.Context(), identity.TenantID, identity.UserID, r.PathValue("id"), req.Body)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, msg)
}

func (u *UserService) handleReopenTicket(w http.ResponseWriter, r *http.Request) {
	identity, ok := requireIdentity(w, r)
	if !ok {
		return
	}
	detail, err := u.ReopenTicket(r.Context(), identity.TenantID, identity.UserID, r.PathValue("id"))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

// CreateTicket persists a user-created ticket with SLA deadlines. P0 is always
// downgraded here; staff escalation is the only path to P0.
func (u *UserService) CreateTicket(ctx context.Context, tenantID, userID string, input TicketInput) (TicketDetail, error) {
	var detail TicketDetail
	tenantID, userID = strings.TrimSpace(tenantID), strings.TrimSpace(userID)
	input.Type = strings.TrimSpace(input.Type)
	input.Subject, input.Description = strings.TrimSpace(input.Subject), strings.TrimSpace(input.Description)
	input.RelatedType, input.RelatedID = strings.TrimSpace(input.RelatedType), strings.TrimSpace(input.RelatedID)
	if tenantID == "" || userID == "" || !validType(input.Type) || input.Subject == "" || input.Description == "" {
		return detail, ErrInvalidInput
	}
	if err := validateFieldLengths([]fieldLimit{
		{"tenant_id", tenantID, 128}, {"user_id", userID, 128},
		{"subject", input.Subject, 200}, {"description", input.Description, 10000},
	}); err != nil {
		return detail, ErrInvalidInput
	}
	priority := input.Priority
	if priority < PriorityP0 || priority > PriorityP3 {
		return detail, ErrInvalidInput
	}
	downgraded := false
	notice := ""
	if priority == PriorityP0 {
		priority = PriorityP1
		downgraded = true
		notice = "P0 is reserved for fund-safety escalation; priority set to P1"
	}
	if input.RelatedType != "" && !validRelatedType(input.RelatedType) {
		return detail, ErrInvalidInput
	}
	now := time.Now().UTC()
	firstDue := u.config.Calendar.AddBusinessMinutes(now, u.config.firstResponseMinutes(priority))
	resolveDue := u.config.Calendar.AddBusinessMinutes(now, u.config.resolveMinutes(priority))
	id, ticketNo := ulid.Make().String(), "T"+ulid.Make().String()
	err := u.withTx(ctx, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `INSERT INTO `+u.table("tickets")+`
			(id, ticket_no, tenant_id, user_id, type, status, priority, subject, description,
			 assignee_id, skill_group, related_type, related_id,
			 sla_first_response_at, sla_resolve_at, created_at, updated_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,NULL,$10,$11,$12,$13,$14,$15,$15)
			RETURNING `+ticketDetailColumns,
			id, ticketNo, tenantID, userID, input.Type, StatusOpen, priority, input.Subject, input.Description,
			nullable(input.SkillGroup), nullable(input.RelatedType), nullable(input.RelatedID), firstDue, resolveDue, now)
		created, err := scanTicketDetail(row)
		if err != nil {
			return err
		}
		detail = created
		_, err = tx.Exec(ctx, `INSERT INTO `+u.table("ticket_sla_state")+`
			(tenant_id, ticket_id, escalation_level, updated_at) VALUES ($1,$2,0,$3)
			ON CONFLICT (tenant_id, ticket_id) DO NOTHING`, tenantID, id, now)
		return err
	})
	if err != nil {
		return detail, err
	}
	detail.PriorityDowngraded = downgraded
	detail.Notice = notice
	return detail, nil
}

func nullable(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return value
}

// ListUserTickets ignores any user_id query parameter; identity comes only
// from context.
func (u *UserService) ListUserTickets(ctx context.Context, tenantID, userID string, limit int, rawCursor string) (TicketPage, error) {
	var page TicketPage
	if tenantID == "" || userID == "" {
		return page, ErrInvalidInput
	}
	if limit < 1 || limit > 200 {
		return page, ErrInvalidInput
	}
	args := []any{tenantID, userID}
	where := `tenant_id = $1 AND user_id = $2`
	if rawCursor != "" {
		cursor, err := parseCursor(rawCursor)
		if err != nil {
			return page, ErrInvalidInput
		}
		args = append(args, cursor.CreatedAt, cursor.ID)
		where += fmt.Sprintf(` AND (created_at, id) < ($%d, $%d)`, len(args)-1, len(args))
	}
	args = append(args, limit+1)
	rows, err := u.pool.Query(ctx, `SELECT `+ticketDetailColumns+` FROM `+u.table("tickets")+
		` WHERE `+where+` ORDER BY created_at DESC, id DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	items := make([]TicketDetail, 0, limit)
	for rows.Next() {
		item, err := scanTicketDetail(rows)
		if err != nil {
			return page, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if len(items) > limit {
		items = items[:limit]
		last := items[len(items)-1]
		page.NextCursor = encodeCursor(last.CreatedAt, last.ID)
	}
	page.Items = items
	return page, nil
}

// GetUserTicket returns only public messages; internal notes never leave the
// staff boundary.
func (u *UserService) GetUserTicket(ctx context.Context, tenantID, userID, ticketID string) (TicketDetail, error) {
	var detail TicketDetail
	row := u.pool.QueryRow(ctx, `SELECT `+ticketDetailColumns+` FROM `+u.table("tickets")+
		` WHERE tenant_id=$1 AND user_id=$2 AND id=$3`, tenantID, userID, ticketID)
	detail, err := scanTicketDetail(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return detail, ErrNotFound
	}
	if err != nil {
		return detail, err
	}
	rows, err := u.pool.Query(ctx, `SELECT m.id, m.ticket_id, m.sender_type, m.sender_id, m.body, m.is_internal, m.created_at
		FROM `+u.table("ticket_messages")+` m
		JOIN `+u.table("tickets")+` t ON t.id = m.ticket_id
		WHERE t.tenant_id=$1 AND t.user_id=$2 AND m.ticket_id=$3 AND m.is_internal=false
		ORDER BY m.id ASC`, tenantID, userID, ticketID)
	if err != nil {
		return detail, err
	}
	defer rows.Close()
	detail.Messages = make([]MessageView, 0)
	for rows.Next() {
		msg, err := scanMessageView(rows)
		if err != nil {
			return detail, err
		}
		detail.Messages = append(detail.Messages, msg)
	}
	return detail, rows.Err()
}

// AppendUserMessage forces sender identity to the authenticated user and
// forbids internal notes from the user boundary.
func (u *UserService) AppendUserMessage(ctx context.Context, tenantID, userID, ticketID, body string) (MessageView, error) {
	var msg MessageView
	body = strings.TrimSpace(body)
	if body == "" || len(body) > 10000 {
		return msg, ErrInvalidInput
	}
	now := time.Now().UTC()
	err := u.withTx(ctx, func(tx pgx.Tx) error {
		var status int
		var resolvedAt, closedAt *time.Time
		err := tx.QueryRow(ctx, `SELECT status, resolved_at, closed_at FROM `+u.table("tickets")+
			` WHERE tenant_id=$1 AND user_id=$2 AND id=$3 FOR UPDATE`, tenantID, userID, ticketID).
			Scan(&status, &resolvedAt, &closedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if canonicalStatus(status, resolvedAt, closedAt) == StatusClosed {
			return ErrConflict
		}
		created, err := scanMessageView(tx.QueryRow(ctx, `INSERT INTO `+u.table("ticket_messages")+`
			(ticket_id, sender_type, sender_id, body, is_internal)
			VALUES ($1,1,$2,$3,false)
			RETURNING id, ticket_id, sender_type, sender_id, body, is_internal, created_at`, ticketID, userID, body))
		if err != nil {
			return err
		}
		msg = created
		_, err = tx.Exec(ctx, `UPDATE `+u.table("tickets")+` SET updated_at=$1 WHERE tenant_id=$2 AND id=$3`, now, tenantID, ticketID)
		return err
	})
	return msg, err
}

// AppendInternalNote writes only to ticket_messages with is_internal=true;
// ticket_events remains a lifecycle log.
func (u *UserService) AppendInternalNote(ctx context.Context, tenantID, actorID, ticketID, body string) error {
	body = strings.TrimSpace(body)
	if body == "" || len(body) > 10000 {
		return ErrInvalidInput
	}
	return u.withTx(ctx, func(tx pgx.Tx) error {
		var exists int
		err := tx.QueryRow(ctx, `SELECT 1 FROM `+u.table("tickets")+` WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, tenantID, ticketID).Scan(&exists)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO `+u.table("ticket_messages")+`
			(ticket_id, sender_type, sender_id, body, is_internal) VALUES ($1,4,$2,$3,true)`, ticketID, actorID, body)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE `+u.table("tickets")+` SET updated_at=$1 WHERE tenant_id=$2 AND id=$3`, time.Now().UTC(), tenantID, ticketID)
		return err
	})
}

// canonicalStatus reconciles legacy admin rows (3=resolved, 4=closed) with the
// seven-state W61 model without rewriting historical data.
func canonicalStatus(raw int, resolvedAt, closedAt *time.Time) int {
	if raw == StatusPendingUser && resolvedAt != nil {
		return StatusResolved
	}
	if raw == StatusResolved && closedAt != nil {
		return StatusClosed
	}
	return raw
}

func (u *UserService) ChangeStatus(ctx context.Context, tenantID, actorID, ticketID string, target int) (TicketDetail, error) {
	var detail TicketDetail
	if target < StatusOpen || target > StatusReopened {
		return detail, ErrInvalidInput
	}
	if target == StatusReopened {
		return u.ReopenTicket(ctx, tenantID, actorID, ticketID)
	}
	err := u.withTx(ctx, func(tx pgx.Tx) error {
		var raw int
		var resolvedAt, closedAt, reopenedAt *time.Time
		err := tx.QueryRow(ctx, `SELECT status, resolved_at, closed_at, reopened_at FROM `+u.table("tickets")+
			` WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, tenantID, ticketID).
			Scan(&raw, &resolvedAt, &closedAt, &reopenedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		current := canonicalStatus(raw, resolvedAt, closedAt)
		if !allowedTransition(current, target) {
			return ErrConflict
		}
		now := time.Now().UTC()
		switch target {
		case StatusResolved:
			resolvedAt, closedAt = &now, nil
		case StatusClosed:
			closedAt = &now
		case StatusPendingUser, StatusInProgress, StatusEscalated:
			resolvedAt, closedAt = nil, nil
		}
		updated, err := scanTicketDetail(tx.QueryRow(ctx, `UPDATE `+u.table("tickets")+`
			SET status=$1, resolved_at=$2, closed_at=$3, reopened_at=$4, updated_at=$5
			WHERE tenant_id=$6 AND id=$7 RETURNING `+ticketDetailColumns,
			target, resolvedAt, closedAt, reopenedAt, now, tenantID, ticketID))
		if err != nil {
			return err
		}
		detail = updated
		return u.recordEvent(ctx, tx, tenantID, ticketID, TicketEventStatus, actorID,
			map[string]any{"from": current, "to": target})
	})
	return detail, err
}

func (u *UserService) ReopenTicket(ctx context.Context, tenantID, userID, ticketID string) (TicketDetail, error) {
	var detail TicketDetail
	err := u.withTx(ctx, func(tx pgx.Tx) error {
		var raw int
		var resolvedAt, closedAt, reopenedAt *time.Time
		err := tx.QueryRow(ctx, `SELECT status, resolved_at, closed_at, reopened_at FROM `+u.table("tickets")+
			` WHERE tenant_id=$1 AND user_id=$2 AND id=$3 FOR UPDATE`, tenantID, userID, ticketID).
			Scan(&raw, &resolvedAt, &closedAt, &reopenedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if canonicalStatus(raw, resolvedAt, closedAt) != StatusClosed || closedAt == nil {
			return ErrConflict
		}
		now := time.Now().UTC()
		if now.Sub(*closedAt) > time.Duration(u.config.ReopenDays)*24*time.Hour+time.Second {
			return ErrReopenExpired
		}
		updated, err := scanTicketDetail(tx.QueryRow(ctx, `UPDATE `+u.table("tickets")+`
			SET status=$1, resolved_at=NULL, closed_at=NULL, reopened_at=$2, updated_at=$2
			WHERE tenant_id=$3 AND id=$4 RETURNING `+ticketDetailColumns,
			StatusReopened, now, tenantID, ticketID))
		if err != nil {
			return err
		}
		detail = updated
		return u.recordEvent(ctx, tx, tenantID, ticketID, TicketEventReopen, userID,
			map[string]any{"closed_at": closedAt})
	})
	return detail, err
}

func (u *UserService) AssignTicket(ctx context.Context, tenantID, actorID, ticketID, assigneeID, skillGroup string) error {
	if strings.TrimSpace(assigneeID) == "" || len(assigneeID) > 128 || len(skillGroup) > 128 {
		return ErrInvalidInput
	}
	return u.withTx(ctx, func(tx pgx.Tx) error {
		now := time.Now().UTC()
		tag, err := tx.Exec(ctx, `UPDATE `+u.table("tickets")+`
			SET assignee_id=$1, skill_group=$2, updated_at=$3 WHERE tenant_id=$4 AND id=$5`,
			assigneeID, nullable(skillGroup), now, tenantID, ticketID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return u.recordEvent(ctx, tx, tenantID, ticketID, TicketEventAssign, actorID,
			map[string]any{"assignee_id": assigneeID, "skill_group": skillGroup})
	})
}

func (u *UserService) EscalateTicket(ctx context.Context, tenantID, actorID, ticketID string, level int, reason string) error {
	if level < 1 || level > 3 {
		return ErrInvalidInput
	}
	reason = strings.TrimSpace(reason)
	if reason == "" || len(reason) > 500 {
		return ErrInvalidInput
	}
	var shouldNotify bool
	err := u.withTx(ctx, func(tx pgx.Tx) error {
		now := time.Now().UTC()
		if _, err := tx.Exec(ctx, `INSERT INTO `+u.table("ticket_sla_state")+`
			(tenant_id, ticket_id, escalation_level, updated_at) VALUES ($1,$2,0,$3)
			ON CONFLICT (tenant_id, ticket_id) DO NOTHING`, tenantID, ticketID, now); err != nil {
			return err
		}
		var current int
		err := tx.QueryRow(ctx, `SELECT escalation_level FROM `+u.table("ticket_sla_state")+
			` WHERE tenant_id=$1 AND ticket_id=$2 FOR UPDATE`, tenantID, ticketID).Scan(&current)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if current+1 != level {
			return ErrConflict
		}
		if _, err := tx.Exec(ctx, `UPDATE `+u.table("ticket_sla_state")+`
			SET escalation_level=$1, alerted_at=$2, updated_at=$2 WHERE tenant_id=$3 AND ticket_id=$4`,
			level, now, tenantID, ticketID); err != nil {
			return err
		}
		shouldNotify = true
		return u.recordEvent(ctx, tx, tenantID, ticketID, TicketEventEscalate, actorID,
			map[string]any{"level": level, "reason": reason})
	})
	if err != nil || !shouldNotify {
		return err
	}
	if err := u.notify(ctx, "escalate", tenantID, ticketID, actorID, reason, map[string]any{"level": level}); err != nil {
		slog.Error("support W61: escalation notice failed", "error", err)
	}
	return nil
}

func (u *UserService) AttachRelated(ctx context.Context, tenantID, actorID, ticketID, relatedType, relatedID string) error {
	if !validRelatedType(relatedType) || strings.TrimSpace(relatedID) == "" || len(relatedID) > 128 {
		return ErrInvalidInput
	}
	return u.withTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE `+u.table("tickets")+`
			SET related_type=$1, related_id=$2, updated_at=$3 WHERE tenant_id=$4 AND id=$5`,
			relatedType, relatedID, time.Now().UTC(), tenantID, ticketID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return u.recordEvent(ctx, tx, tenantID, ticketID, TicketEventAttach, actorID,
			map[string]any{"related_type": relatedType, "related_id": relatedID})
	})
}

func (u *UserService) DetachRelated(ctx context.Context, tenantID, actorID, ticketID string) error {
	return u.withTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE `+u.table("tickets")+`
			SET related_type=NULL, related_id=NULL, updated_at=$1 WHERE tenant_id=$2 AND id=$3`,
			time.Now().UTC(), tenantID, ticketID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return u.recordEvent(ctx, tx, tenantID, ticketID, TicketEventDetach, actorID, map[string]any{})
	})
}

func (u *UserService) MarkFirstResponse(ctx context.Context, tenantID, actorID, ticketID string) error {
	now := time.Now().UTC()
	tag, err := u.pool.Exec(ctx, `UPDATE `+u.table("tickets")+`
		SET first_response_at=COALESCE(first_response_at,$1), updated_at=$1
		WHERE tenant_id=$2 AND id=$3`, now, tenantID, ticketID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return u.recordAccess(ctx, tenantID, actorID, "first_response", "ticket", ticketID, nil)
}

func (u *UserService) RateTicket(ctx context.Context, tenantID, userID, ticketID string, score int, comment string) error {
	if score < 1 || score > 5 || len(comment) > 1000 {
		return ErrInvalidInput
	}
	low := score <= u.config.LowSatisfactionScore
	var shouldNotify bool
	err := u.withTx(ctx, func(tx pgx.Tx) error {
		var raw int
		var resolvedAt, closedAt *time.Time
		err := tx.QueryRow(ctx, `SELECT status, resolved_at, closed_at FROM `+u.table("tickets")+
			` WHERE tenant_id=$1 AND user_id=$2 AND id=$3 FOR UPDATE`, tenantID, userID, ticketID).
			Scan(&raw, &resolvedAt, &closedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		current := canonicalStatus(raw, resolvedAt, closedAt)
		if current != StatusResolved && current != StatusClosed {
			return ErrConflict
		}
		_, err = tx.Exec(ctx, `UPDATE `+u.table("tickets")+` SET satisfaction=$1, updated_at=$2
			WHERE tenant_id=$3 AND id=$4`, score, time.Now().UTC(), tenantID, ticketID)
		if err != nil {
			return err
		}
		if !low {
			return nil
		}
		shouldNotify = true
		_, err = tx.Exec(ctx, `INSERT INTO `+u.table("ticket_followups")+`
			(id, tenant_id, ticket_id, user_id, score, comment, status)
			VALUES ($1,$2,$3,$4,$5,$6,1)`, "F"+ulid.Make().String(), tenantID, ticketID, userID, score, comment)
		return err
	})
	if err != nil || !shouldNotify {
		return err
	}
	if err := u.notify(ctx, "low_satisfaction", tenantID, ticketID, userID, comment, map[string]any{"score": score}); err != nil {
		slog.Error("support W61: satisfaction notice failed", "error", err)
	}
	return nil
}

func (u *UserService) AutoClosePending(ctx context.Context, now time.Time) ([]string, error) {
	closed := make([]string, 0)
	cutoff := now.Add(-time.Duration(u.config.AutoCloseDays) * 24 * time.Hour)
	rows, err := u.pool.Query(ctx, `SELECT id, tenant_id FROM `+u.table("tickets")+
		` WHERE status=$1 AND resolved_at IS NULL AND updated_at < $2`, StatusPendingUser, cutoff)
	if err != nil {
		return nil, err
	}
	type candidate struct{ id, tenantID string }
	candidates := make([]candidate, 0)
	for rows.Next() {
		var item candidate
		if err := rows.Scan(&item.id, &item.tenantID); err != nil {
			rows.Close()
			return nil, err
		}
		candidates = append(candidates, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	for _, item := range candidates {
		err := u.withTx(ctx, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `UPDATE `+u.table("tickets")+`
				SET status=$1, closed_at=$2, updated_at=$2
				WHERE tenant_id=$3 AND id=$4 AND status=$5 AND resolved_at IS NULL`,
				StatusClosed, now, item.tenantID, item.id, StatusPendingUser)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return nil
			}
			return u.recordEvent(ctx, tx, item.tenantID, item.id, TicketEventAutoClose, "system",
				map[string]any{"days": u.config.AutoCloseDays})
		})
		if err != nil {
			return closed, err
		}
		closed = append(closed, item.id)
	}
	return closed, nil
}
