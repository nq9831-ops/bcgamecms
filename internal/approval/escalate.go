package approval

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// AuditEvent describes a single audit-log entry emitted when an approval
// transitions. Before/After carry the state delta when meaningful.
type AuditEvent struct {
	TenantID   string
	ActorID    string
	ActorRole  string
	Action     string
	ObjectType string
	ObjectID   string
	ReasonCode string
	Note       string
	Before     any
	After      any
}

// AuditSink receives approval lifecycle events for the admin audit log.
type AuditSink interface {
	Record(ctx context.Context, e AuditEvent) error
}

// Notifier fans out approval lifecycle notifications to a user.
type Notifier interface {
	Notify(ctx context.Context, tenantID, userID, topic, subject, body string) error
}

// SetAuditSink installs the audit sink used by all completion paths.
func (s *Store) SetAuditSink(sink AuditSink) { s.audit = sink }

// SetNotifier installs the notification sink used by all completion paths.
func (s *Store) SetNotifier(n Notifier) { s.notifier = n }

// Withdraw cancels a still-pending approval that has not yet been acted on.
// Only the original requester may withdraw, and only before any approver has
// acted on the current flow.
func (s *Store) Withdraw(ctx context.Context, tenantID, approvalID, actor string) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var requestedBy string
	var status Status
	err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT requested_by, status FROM %s WHERE id=$1 AND tenant_id=$2 FOR UPDATE`, s.tables.approvals),
		approvalID, tenantID).Scan(&requestedBy, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return &Violation{Code: "ADM_APPROVAL_NOT_FOUND", HTTPStatus: 404}
	}
	if err != nil {
		return err
	}
	if requestedBy != actor {
		return &Violation{Code: "ADM_APPROVAL_NOT_REQUESTER", HTTPStatus: 403}
	}
	var acted int
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE approval_id=$1 AND acted_by IS NOT NULL`, s.tables.steps), approvalID).Scan(&acted); err != nil {
		return err
	}
	if acted > 0 {
		return &Violation{Code: "ADM_APPROVAL_ALREADY_ACTED", HTTPStatus: 409}
	}
	if status != StatusPending {
		return &Violation{Code: "ADM_APPROVAL_STATE_INVALID", HTTPStatus: 409}
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET status=$1, finished_at=now() WHERE id=$2`, s.tables.approvals), StatusWithdrawn, approvalID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.record(ctx, AuditEvent{TenantID: tenantID, ActorID: actor, Action: "approval.withdraw", ObjectType: "approval", ObjectID: approvalID})
	return nil
}

// Delegate records a delegation of principal's approval authority to delegate
// over an explicit time window. Replays for the same (tenant, principal,
// delegate) update the window in place. Self-delegation and inverted windows
// are rejected as invalid; whether the delegate's scope stays within the
// principal's is enforced by admin RBAC at wiring time.
func (s *Store) Delegate(ctx context.Context, tenantID, principal, delegate string, from, to time.Time) error {
	if principal == "" || delegate == "" || principal == delegate {
		return &Violation{Code: "ADM_APPROVAL_INVALID", HTTPStatus: 422, Detail: "invalid delegation"}
	}
	if !to.After(from) {
		return &Violation{Code: "ADM_APPROVAL_INVALID", HTTPStatus: 422, Detail: "invalid delegation window"}
	}
	if _, err := s.pool.Exec(ctx, fmt.Sprintf(`INSERT INTO %s (id,tenant_id,principal,delegate,starts_at,ends_at)
		VALUES ($1,$2,$3,$4,$5,$6)
		ON CONFLICT (tenant_id, principal, delegate) DO UPDATE SET starts_at=EXCLUDED.starts_at, ends_at=EXCLUDED.ends_at`, s.tables.delegations),
		newID(), tenantID, principal, delegate, from, to); err != nil {
		return err
	}
	s.record(ctx, AuditEvent{TenantID: tenantID, ActorID: principal, Action: "approval.delegate", ObjectType: "delegation", ObjectID: delegate})
	return nil
}

// EscalateDue marks every pending approval whose current step is past its SLA
// as timed out, writing an audit event and notifying the requester. It returns
// the number of approvals escalated. The guarded UPDATE (status=1) makes the
// scan idempotent: a second pass finds nothing to escalate.
func (s *Store) EscalateDue(ctx context.Context) (int, error) {
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`SELECT a.id, a.tenant_id, a.requested_by, a.object_type, a.object_id
		FROM %s a JOIN %s st ON st.approval_id = a.id AND st.step_no = a.current_step
		WHERE a.status=1 AND st.acted_by IS NULL AND st.sla_at IS NOT NULL AND st.sla_at <= now()
		ORDER BY st.sla_at, a.id FOR UPDATE OF a SKIP LOCKED`, s.tables.approvals, s.tables.steps))
	if err != nil {
		return 0, err
	}
	type item struct{ id, tenant, requester, objectType, objectID string }
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.id, &it.tenant, &it.requester, &it.objectType, &it.objectID); err != nil {
			rows.Close()
			return 0, err
		}
		items = append(items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	count := 0
	for _, it := range items {
		tag, err := s.pool.Exec(ctx, fmt.Sprintf(`UPDATE %s SET status=$1, finished_at=now() WHERE id=$2 AND status=1`, s.tables.approvals), StatusTimeout, it.id)
		if err != nil {
			return count, err
		}
		if tag.RowsAffected() == 0 {
			continue
		}
		count++
		s.record(ctx, AuditEvent{TenantID: it.tenant, ActorID: "system", Action: "approval.escalate", ObjectType: it.objectType, ObjectID: it.objectID, ReasonCode: "ADM_APPROVAL_TIMEOUT"})
		s.notify(ctx, it.tenant, it.requester, "approval_timeout", "审批超时", "审批单 "+it.id+" 已超时升级")
	}
	return count, nil
}

// record best-effort forwards an audit event to the installed sink.
func (s *Store) record(ctx context.Context, e AuditEvent) {
	if s.audit == nil {
		return
	}
	_ = s.audit.Record(ctx, e)
}

// notify best-effort forwards a notification to the installed notifier.
func (s *Store) notify(ctx context.Context, tenantID, userID, topic, subject, body string) {
	if s.notifier == nil {
		return
	}
	_ = s.notifier.Notify(ctx, tenantID, userID, topic, subject, body)
}
