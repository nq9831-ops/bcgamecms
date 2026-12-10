package support

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"bcgame/internal/api"
	"bcgame/internal/filestore"
)

var csStoreRuntime = struct {
	sync.RWMutex
	files map[*Store]filestore.Store
}{files: make(map[*Store]filestore.Store)}

// SetFileStore injects the W0 filestore. CS code never opens storage directly.
func (s *Store) SetFileStore(fs filestore.Store) {
	csStoreRuntime.Lock()
	defer csStoreRuntime.Unlock()
	if fs == nil {
		delete(csStoreRuntime.files, s)
		return
	}
	csStoreRuntime.files[s] = fs
}

func (s *Store) fileStore() filestore.Store {
	csStoreRuntime.RLock()
	defer csStoreRuntime.RUnlock()
	return csStoreRuntime.files[s]
}

// exec runs a single statement in its own transaction; databasePool intentionally
// exposes no Exec method, so all W60 writes go through this helper.
func (s *Store) exec(ctx context.Context, sql string, args ...any) error {
	_, err := s.poolExec(ctx, sql, args...)
	return err
}

func (s *Store) poolExec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if pool, ok := s.pool.(interface {
		Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	}); ok {
		return pool.Exec(ctx, sql, args...)
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, sql, args...)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return pgconn.CommandTag{}, err
	}
	return tag, nil
}

type w61Executor interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

type w61Pool interface {
	w61Executor
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

// UserService owns the W61 ticket, FAQ and bot workflows. It is intentionally
// separate from the legacy admin Store handlers so those signatures and
// response shapes remain untouched.
type UserService struct {
	pool      w61Pool
	schema    string
	config    Config
	notifier  Notifier
	botData   BotDataProvider
	agents    AgentAvailability
	docReader FullDocumentReader
	perm      PermissionChecker
	otp       OTPVerifier
	accessLog *BatchRateLimiter
}

type UserServiceOption func(*UserService)

func WithNotifier(notifier Notifier) UserServiceOption {
	return func(s *UserService) { s.notifier = notifier }
}

func WithBotData(data BotDataProvider) UserServiceOption {
	return func(s *UserService) { s.botData = data }
}

func WithAgentAvailability(agents AgentAvailability) UserServiceOption {
	return func(s *UserService) { s.agents = agents }
}

func WithDocumentAccess(reader FullDocumentReader, perm PermissionChecker, otp OTPVerifier) UserServiceOption {
	return func(s *UserService) {
		s.docReader = reader
		s.perm = perm
		s.otp = otp
	}
}

func NewUserService(pool w61Pool, schema string, cfg Config, opts ...UserServiceOption) (*UserService, error) {
	if pool == nil {
		return nil, ErrInvalidInput
	}
	if len(schema) > 63 || !identifierRE.MatchString(schema) {
		return nil, ErrInvalidInput
	}
	service := &UserService{
		pool:      pool,
		schema:    schema,
		config:    cfg.withDefaults(),
		accessLog: NewBatchRateLimiter(100, time.Minute),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(service)
		}
	}
	return service, nil
}

func (u *UserService) table(name string) string {
	return pgx.Identifier{u.schema, name}.Sanitize()
}

func (u *UserService) databaseError(w http.ResponseWriter, operation string, err error) {
	slog.Error("support W61 database operation failed", "operation", operation, "error", err)
	writeError(w, http.StatusInternalServerError, "internal_error", "database operation failed")
}

func requireIdentity(w http.ResponseWriter, r *http.Request) (api.Identity, bool) {
	identity, ok := api.IdentityFromContext(r.Context())
	if !ok || identity.TenantID == "" || identity.UserID == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authenticated identity is required")
		return api.Identity{}, false
	}
	return identity, true
}

func (u *UserService) withTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := u.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (u *UserService) recordEvent(ctx context.Context, exec w61Executor, tenantID, ticketID, eventType, actorID string, meta map[string]any) error {
	if meta == nil {
		meta = map[string]any{}
	}
	actorType := 2
	if actorID == "" || actorID == "system" {
		actorType = 4
	}
	_, err := exec.Exec(ctx, `INSERT INTO `+u.table("ticket_events")+`
		(tenant_id, ticket_id, event_type, actor_type, actor_id, visibility, content, meta)
		VALUES ($1,$2,$3,$4,$5,2,$6,$7)`, tenantID, ticketID, eventType, actorType, actorID, eventType, meta)
	return err
}

func (u *UserService) recordAccess(ctx context.Context, tenantID, actorID, action, objectType, objectID string, detail map[string]any) error {
	if detail == nil {
		detail = map[string]any{}
	}
	_, err := u.pool.Exec(ctx, `INSERT INTO `+u.table("support_access_logs")+`
		(tenant_id, actor_id, action, object_type, object_id, detail) VALUES ($1,$2,$3,$4,$5,$6)`,
		tenantID, actorID, action, objectType, objectID, detail)
	return err
}

func (u *UserService) notify(ctx context.Context, topic, tenantID, ticketID, actorID, reason string, payload map[string]any) error {
	if u.notifier == nil {
		return nil
	}
	return u.notifier.Notify(ctx, TicketNotice{
		Topic: topic, TenantID: tenantID, TicketID: ticketID,
		ActorID: actorID, Reason: reason, Payload: payload,
	})
}

const ticketDetailColumns = `id, ticket_no, tenant_id, user_id, type, status, priority,
 subject, description, assignee_id, skill_group, related_type, related_id,
 sla_first_response_at, sla_resolve_at, first_response_at, resolved_at, closed_at,
 reopened_at, satisfaction, created_at, updated_at`

func scanTicketDetail(row rowScanner) (TicketDetail, error) {
	var detail TicketDetail
	var assignee, skill, relatedType, relatedID pgtype.Text
	var satisfaction pgtype.Int2
	err := row.Scan(&detail.ID, &detail.TicketNo, &detail.TenantID, &detail.UserID,
		&detail.Type, &detail.Status, &detail.Priority, &detail.Subject, &detail.Description,
		&assignee, &skill, &relatedType, &relatedID,
		&detail.SLAFirstResponseAt, &detail.SLAResolveAt, &detail.FirstResponseAt,
		&detail.ResolvedAt, &detail.ClosedAt, &detail.ReopenedAt,
		&satisfaction, &detail.CreatedAt, &detail.UpdatedAt)
	if err != nil {
		return detail, err
	}
	if assignee.Valid {
		detail.AssigneeID = assignee.String
	}
	if skill.Valid {
		detail.SkillGroup = skill.String
	}
	if relatedType.Valid {
		detail.RelatedType = relatedType.String
	}
	if relatedID.Valid {
		detail.RelatedID = relatedID.String
	}
	if satisfaction.Valid {
		value := int(satisfaction.Int16)
		detail.Satisfaction = &value
	}
	return detail, nil
}

func scanMessageView(row rowScanner) (MessageView, error) {
	var msg MessageView
	err := row.Scan(&msg.ID, &msg.TicketID, &msg.SenderType, &msg.SenderID,
		&msg.Body, &msg.IsInternal, &msg.CreatedAt)
	return msg, err
}

func errorStatus(err error) int {
	switch {
	case err == nil:
		return http.StatusOK
	case isErr(err, ErrNotFound):
		return http.StatusNotFound
	case isErr(err, ErrForbidden):
		return http.StatusForbidden
	case isErr(err, ErrInvalidInput):
		return http.StatusBadRequest
	case isErr(err, ErrConflict), isErr(err, ErrReopenExpired):
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
}

func isErr(err, target error) bool {
	for err != nil {
		if err == target {
			return true
		}
		type unwrapper interface{ Unwrap() error }
		wrapped, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = wrapped.Unwrap()
	}
	return false
}

func writeServiceError(w http.ResponseWriter, err error) {
	status := errorStatus(err)
	code := "internal_error"
	message := "database operation failed"
	switch status {
	case http.StatusBadRequest:
		code, message = "invalid_request", err.Error()
	case http.StatusNotFound:
		code, message = "not_found", err.Error()
	case http.StatusForbidden:
		code, message = "forbidden", err.Error()
	case http.StatusConflict:
		code, message = "state_conflict", err.Error()
	}
	writeError(w, status, code, message)
}
