// Package support implements the admin ticket workflow.
package support

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"

	"bcgame/internal/api"
)

type databasePool interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

// Store persists support tickets in an isolated schema.
type Store struct {
	pool   databasePool
	schema string
}

var (
	errInvalidInput = errors.New("invalid input")
	errNotFound     = errors.New("ticket not found")
	errConflict     = errors.New("invalid ticket state transition")
	identifierRE    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

	maxRequestBytes int64 = 1 << 20
)

// NewStore creates a ticket store without applying migrations.
func NewStore(pool *pgxpool.Pool, schema string) (*Store, error) {
	if pool == nil {
		return nil, fmt.Errorf("support: nil pool")
	}
	if len(schema) > 63 || !identifierRE.MatchString(schema) {
		return nil, fmt.Errorf("support: invalid schema identifier %q", schema)
	}
	return &Store{pool: pool, schema: schema}, nil
}

type ticket struct {
	ID                string     `json:"id"`
	TicketNo          string     `json:"ticket_no"`
	TenantID          string     `json:"tenant_id"`
	UserID            string     `json:"user_id"`
	Type              string     `json:"type"`
	Status            int        `json:"status"`
	Priority          int        `json:"priority"`
	Subject           string     `json:"subject"`
	Description       string     `json:"description"`
	ResolvedAt        *time.Time `json:"resolved_at"`
	ClosedAt          *time.Time `json:"closed_at"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	Messages          []message  `json:"messages,omitempty"`
	NextMessageCursor string     `json:"next_message_cursor,omitempty"`
}

type message struct {
	ID         int64     `json:"id"`
	TicketID   string    `json:"ticket_id"`
	SenderType int       `json:"sender_type"`
	SenderID   *string   `json:"sender_id"`
	Body       string    `json:"body"`
	IsInternal bool      `json:"is_internal"`
	CreatedAt  time.Time `json:"created_at"`
}

type createRequest struct {
	TenantID    string `json:"tenant_id"`
	UserID      string `json:"user_id"`
	Type        string `json:"type"`
	Priority    *int   `json:"priority"`
	Subject     string `json:"subject"`
	Description string `json:"description"`
}

type updateRequest struct {
	Status *int `json:"status"`
}

type messageRequest struct {
	SenderType *int   `json:"sender_type"`
	SenderID   string `json:"sender_id"`
	Body       string `json:"body"`
	IsInternal bool   `json:"is_internal"`
}

const ticketColumns = `id, ticket_no, tenant_id, user_id, type, status, priority,
 subject, description, resolved_at, closed_at, created_at, updated_at`

// RegisterRoutes registers the admin ticket endpoints.
func (s *Store) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/admin/tickets", s.createTicket)
	mux.HandleFunc("GET /v1/admin/tickets", s.listTickets)
	mux.HandleFunc("GET /v1/admin/tickets/{id}", s.getTicket)
	mux.HandleFunc("PATCH /v1/admin/tickets/{id}", s.updateTicket)
	mux.HandleFunc("POST /v1/admin/tickets/{id}/messages", s.appendMessage)
}

// RegisterUserRoutes registers the W61 user-facing endpoints through an
// independent service. The legacy admin handlers above are untouched.
func (s *Store) RegisterUserRoutes(mux *http.ServeMux) {
	pool, ok := s.pool.(w61Pool)
	if !ok {
		slog.Error("support: store pool cannot register W61 user routes")
		return
	}
	service, err := NewUserService(pool, s.schema, DefaultConfig())
	if err != nil {
		slog.Error("support: invalid store for W61 user routes", "error", err)
		return
	}
	service.RegisterRoutes(mux)
}

func (s *Store) createTicket(w http.ResponseWriter, r *http.Request) {
	var req createRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if err := validateFieldLengths([]fieldLimit{
		{"tenant_id", req.TenantID, 128}, {"user_id", req.UserID, 128},
		{"subject", req.Subject, 200}, {"description", req.Description, 10000},
	}); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	req.TenantID = strings.TrimSpace(req.TenantID)
	req.UserID = strings.TrimSpace(req.UserID)
	req.Subject = strings.TrimSpace(req.Subject)
	req.Description = strings.TrimSpace(req.Description)
	if req.TenantID == "" || req.UserID == "" || req.Type == "" || req.Subject == "" || req.Description == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "tenant_id, user_id, type, subject and description are required")
		return
	}
	if !validType(req.Type) {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid ticket type")
		return
	}
	priority := 2
	if req.Priority != nil {
		priority = *req.Priority
	}
	if priority < 0 || priority > 3 {
		writeError(w, http.StatusBadRequest, "invalid_request", "priority must be between 0 and 3")
		return
	}
	id := ulid.Make().String()
	ticketNo := "T" + ulid.Make().String()
	row := s.pool.QueryRow(r.Context(), `INSERT INTO `+s.table("tickets")+`
		(id, ticket_no, tenant_id, user_id, type, status, priority, subject, description)
		VALUES ($1, $2, $3, $4, $5, 1, $6, $7, $8) RETURNING `+ticketColumns,
		id, ticketNo, req.TenantID, req.UserID, req.Type, priority, req.Subject, req.Description)
	created, err := scanTicket(row)
	if err != nil {
		s.databaseError(w, "create ticket", err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Store) listTickets(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	tenantID := query.Get("tenant_id")
	if strings.TrimSpace(tenantID) == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "tenant_id is required")
		return
	}
	if len(tenantID) > 128 {
		writeError(w, http.StatusBadRequest, "invalid_request", "tenant_id must not exceed 128 bytes")
		return
	}
	tenantID = strings.TrimSpace(tenantID)
	status, err := optionalStatus(query.Get("status"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	limit := 50
	if raw := query.Get("limit"); raw != "" {
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 200 {
			writeError(w, http.StatusBadRequest, "invalid_request", "limit must be between 1 and 200")
			return
		}
	}
	args := []any{tenantID}
	where := "tenant_id = $1"
	if status != nil {
		args = append(args, *status)
		where += fmt.Sprintf(" AND status = $%d", len(args))
	}
	if raw := query.Get("cursor"); raw != "" {
		cursor, err := parseCursor(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		args = append(args, cursor.CreatedAt, cursor.ID)
		where += fmt.Sprintf(" AND (created_at, id) < ($%d, $%d)", len(args)-1, len(args))
	}
	args = append(args, limit+1)
	rows, err := s.pool.Query(r.Context(), `SELECT `+ticketColumns+` FROM `+s.table("tickets")+
		` WHERE `+where+` ORDER BY created_at DESC, id DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		s.databaseError(w, "list tickets", err)
		return
	}
	defer rows.Close()
	items := make([]ticket, 0, limit)
	for rows.Next() {
		item, err := scanTicket(rows)
		if err != nil {
			s.databaseError(w, "scan ticket", err)
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		s.databaseError(w, "list tickets", err)
		return
	}
	nextCursor := ""
	if len(items) > limit {
		items = items[:limit]
		last := items[len(items)-1]
		nextCursor = encodeCursor(last.CreatedAt, last.ID)
	}
	writeJSON(w, http.StatusOK, struct {
		Items      []ticket `json:"items"`
		NextCursor string   `json:"next_cursor"`
	}{Items: items, NextCursor: nextCursor})
}

func (s *Store) getTicket(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.databaseError(w, "begin get", err)
		return
	}
	defer tx.Rollback(ctx)
	item, err := scanTicket(tx.QueryRow(ctx, `SELECT `+ticketColumns+` FROM `+
		s.table("tickets")+` WHERE id = $1`, r.PathValue("id")))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "not_found", "ticket not found")
		return
	}
	if err != nil {
		s.databaseError(w, "get ticket", err)
		return
	}
	messageLimit, messageCursor, err := parseMessagePage(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	messageQuery := `SELECT id, ticket_id, sender_type, sender_id, body, is_internal, created_at
		FROM ` + s.table("ticket_messages") + ` WHERE ticket_id = $1`
	messageArgs := []any{item.ID}
	if messageCursor > 0 {
		messageArgs = append(messageArgs, messageCursor)
		messageQuery += fmt.Sprintf(` AND id > $%d`, len(messageArgs))
	}
	messageArgs = append(messageArgs, messageLimit+1)
	messageQuery += fmt.Sprintf(` ORDER BY id ASC LIMIT $%d`, len(messageArgs))
	rows, err := tx.Query(ctx, messageQuery, messageArgs...)
	if err != nil {
		s.databaseError(w, "get messages", err)
		return
	}
	defer rows.Close()
	item.Messages = make([]message, 0)
	for rows.Next() {
		msg, err := scanMessage(rows)
		if err != nil {
			s.databaseError(w, "scan message", err)
			return
		}
		item.Messages = append(item.Messages, msg)
	}
	if err := rows.Err(); err != nil {
		s.databaseError(w, "get messages", err)
		return
	}
	if len(item.Messages) > messageLimit {
		item.Messages = item.Messages[:messageLimit]
		item.NextMessageCursor = encodeMessageCursor(item.Messages[len(item.Messages)-1].ID)
	}
	if err := tx.Commit(ctx); err != nil {
		s.databaseError(w, "commit get", err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Store) updateTicket(w http.ResponseWriter, r *http.Request) {
	var req updateRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if req.Status == nil || *req.Status < 1 || *req.Status > 4 {
		writeError(w, http.StatusBadRequest, "invalid_request", "status must be between 1 and 4")
		return
	}
	target := *req.Status
	ctx := r.Context()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		s.databaseError(w, "begin update", err)
		return
	}
	defer tx.Rollback(ctx)
	var current int
	var resolvedAt, closedAt *time.Time
	err = tx.QueryRow(ctx, `SELECT status, resolved_at, closed_at FROM `+s.table("tickets")+` WHERE id = $1 FOR UPDATE`, r.PathValue("id")).Scan(&current, &resolvedAt, &closedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "not_found", "ticket not found")
		return
	}
	if err != nil {
		s.databaseError(w, "lock ticket", err)
		return
	}
	if !allowedTransition(current, target) {
		writeError(w, http.StatusConflict, "state_conflict", fmt.Sprintf("cannot transition ticket from status %d to %d", current, target))
		return
	}
	now := time.Now().UTC()
	switch target {
	case 2:
		resolvedAt, closedAt = nil, nil
	case 3:
		resolvedAt = &now
	case 4:
		closedAt = &now
	}
	updated, err := scanTicket(tx.QueryRow(ctx, `UPDATE `+s.table("tickets")+`
		SET status = $1, resolved_at = $2, closed_at = $3, updated_at = $4 WHERE id = $5 RETURNING `+ticketColumns,
		target, resolvedAt, closedAt, now, r.PathValue("id")))
	if err != nil {
		s.databaseError(w, "update ticket", err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.databaseError(w, "commit update", err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Store) appendMessage(w http.ResponseWriter, r *http.Request) {
	var req messageRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if err := validateFieldLengths([]fieldLimit{
		{"sender_id", req.SenderID, 128}, {"body", req.Body, 10000},
	}); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if strings.TrimSpace(req.Body) == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "body is required")
		return
	}
	senderType := 2
	if req.SenderType != nil {
		senderType = *req.SenderType
	}
	if senderType < 1 || senderType > 4 {
		writeError(w, http.StatusBadRequest, "invalid_request", "sender_type must be between 1 and 4")
		return
	}
	ctx := r.Context()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		s.databaseError(w, "begin message", err)
		return
	}
	defer tx.Rollback(ctx)
	var status int
	err = tx.QueryRow(ctx, `SELECT status FROM `+s.table("tickets")+` WHERE id = $1 FOR UPDATE`, r.PathValue("id")).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "not_found", "ticket not found")
		return
	}
	if err != nil {
		s.databaseError(w, "lock ticket", err)
		return
	}
	if status == 4 {
		writeError(w, http.StatusConflict, "state_conflict", "cannot append a message to a closed ticket")
		return
	}
	var senderID *string
	if req.SenderID != "" {
		senderID = &req.SenderID
	}
	msg, err := scanMessage(tx.QueryRow(ctx, `INSERT INTO `+s.table("ticket_messages")+
		` (ticket_id, sender_type, sender_id, body, is_internal) VALUES ($1, $2, $3, $4, $5)
		RETURNING id, ticket_id, sender_type, sender_id, body, is_internal, created_at`,
		r.PathValue("id"), senderType, senderID, req.Body, req.IsInternal))
	if err != nil {
		s.databaseError(w, "insert message", err)
		return
	}
	// Capture time after FOR UPDATE so a lock wait cannot move updated_at backwards.
	updatedAt := time.Now().UTC()
	if _, err := tx.Exec(ctx, `UPDATE `+s.table("tickets")+` SET updated_at = $1 WHERE id = $2`, updatedAt, r.PathValue("id")); err != nil {
		s.databaseError(w, "touch ticket", err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.databaseError(w, "commit message", err)
		return
	}
	writeJSON(w, http.StatusCreated, msg)
}

func allowedTransition(from, to int) bool {
	switch from {
	case StatusOpen:
		return to == StatusInProgress || to == StatusPendingUser || to == StatusResolved || to == StatusEscalated
	case StatusInProgress:
		return to == StatusPendingUser || to == StatusResolved || to == StatusClosed || to == StatusEscalated
	case StatusPendingUser:
		return to == StatusInProgress || to == StatusResolved || to == StatusClosed || to == StatusEscalated
	case StatusResolved:
		return to == StatusClosed || to == StatusReopened
	case StatusClosed:
		return to == StatusReopened
	case StatusEscalated:
		return to == StatusInProgress || to == StatusPendingUser || to == StatusResolved || to == StatusClosed
	case StatusReopened:
		return to == StatusInProgress || to == StatusPendingUser || to == StatusResolved || to == StatusClosed || to == StatusEscalated
	default:
		return false
	}
}

func validType(value string) bool {
	switch value {
	case "deposit", "withdrawal", "bet", "account", "kyc", "promo", "complaint", "other":
		return true
	default:
		return false
	}
}

func optionalStatus(raw string) (*int, error) {
	if raw == "" {
		return nil, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 || value > 4 {
		return nil, errors.New("status must be between 1 and 4")
	}
	return &value, nil
}

type ticketCursor struct {
	CreatedAt time.Time `json:"created_at"`
	ID        string    `json:"id"`
}

func parseMessagePage(query url.Values) (int, int64, error) {
	limit := 200
	if raw := query.Get("message_limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 200 {
			return 0, 0, errors.New("message_limit must be between 1 and 200")
		}
		limit = parsed
	}
	raw := query.Get("message_cursor")
	if raw == "" {
		return limit, 0, nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return 0, 0, errors.New("invalid message cursor")
	}
	cursor, err := strconv.ParseInt(string(decoded), 10, 64)
	if err != nil || cursor < 1 {
		return 0, 0, errors.New("invalid message cursor")
	}
	return limit, cursor, nil
}

func encodeMessageCursor(id int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(id, 10)))
}

func parseCursor(raw string) (ticketCursor, error) {
	var cursor ticketCursor
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return cursor, errors.New("invalid cursor encoding")
	}
	if err := json.Unmarshal(data, &cursor); err != nil || cursor.CreatedAt.IsZero() || cursor.CreatedAt.Year() < 1 || cursor.ID == "" {
		return cursor, errors.New("invalid cursor payload")
	}
	return cursor, nil
}

func encodeCursor(createdAt time.Time, id string) string {
	data, _ := json.Marshal(ticketCursor{CreatedAt: createdAt, ID: id})
	return base64.RawURLEncoding.EncodeToString(data)
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanTicket(row rowScanner) (ticket, error) {
	var item ticket
	err := row.Scan(&item.ID, &item.TicketNo, &item.TenantID, &item.UserID, &item.Type, &item.Status,
		&item.Priority, &item.Subject, &item.Description, &item.ResolvedAt, &item.ClosedAt, &item.CreatedAt, &item.UpdatedAt)
	return item, err
}

func scanMessage(row rowScanner) (message, error) {
	var msg message
	err := row.Scan(&msg.ID, &msg.TicketID, &msg.SenderType, &msg.SenderID, &msg.Body, &msg.IsInternal, &msg.CreatedAt)
	return msg, err
}

func (s *Store) table(name string) string {
	return pgx.Identifier{s.schema, name}.Sanitize()
}

func (s *Store) databaseError(w http.ResponseWriter, operation string, _ error) {
	slog.Error("support: database operation failed", "operation", operation)
	writeError(w, http.StatusInternalServerError, "internal_error", "database operation failed")
}

type fieldLimit struct {
	name  string
	value string
	max   int
}

func validateFieldLengths(fields []fieldLimit) error {
	for _, field := range fields {
		if len(field.value) > field.max {
			return fmt.Errorf("%s must not exceed %d bytes", field.name, field.max)
		}
	}
	return nil
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dest any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dest); err != nil {
		var sizeErr *http.MaxBytesError
		if errors.As(err, &sizeErr) {
			return errors.New("request body must not exceed 1 MiB")
		}
		return err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		var sizeErr *http.MaxBytesError
		if errors.As(err, &sizeErr) {
			return errors.New("request body must not exceed 1 MiB")
		}
		return errors.New("request body must contain a single JSON object")
	}
	return nil
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{"code": code, "message": message},
	})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	if err := api.WriteJSON(w, status, value); err != nil {
		slog.Error("support: encode response failed", "error", err)
	}
}
