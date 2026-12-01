package responsible

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/oklog/ulid/v2"
)

// rg_limit_changes.status values (spec §3.1).
const (
	limitChangePending  int16 = 1
	limitChangeApplied  int16 = 2
	limitChangeCanceled int16 = 3
)

// rg_restrictions.kind values (spec §3.1).
const (
	restrictionCoolingOff  int16 = 1
	restrictionSelfExclude int16 = 2
)

// Audit roles written to rg_events.actor_role.
const (
	actorRolePlayer = "player"
	actorRoleAdmin  = "admin"
	actorRoleSystem = "system"
)

// Audit actions written to rg_events.action.
const (
	actionLimitSet             = "limit_set"
	actionLimitChangeRequested = "limit_change_requested"
	actionLimitChangeCanceled  = "limit_change_canceled"
	actionLimitChangeApplied   = "limit_change_applied"
	actionLimitAdminSet        = "limit_admin_set"
)

// PendingLimit describes a limit change that takes effect later. A nil Value
// (removal of the limit) marshals as null.
type PendingLimit struct {
	ID          string    `json:"id"`
	Kind        Kind      `json:"kind"`
	Period      Period    `json:"period"`
	Value       *int64    `json:"value"`
	EffectiveAt time.Time `json:"effective_at"`
}

// limitChange is a row of rg_limit_changes read inside a transaction.
type limitChange struct {
	ID          string
	Currency    string
	Kind        Kind
	Period      Period
	Value       *int64
	RequestedAt time.Time
	EffectiveAt time.Time
}

// SetLimit records a player limit change.
//
// A decrease (or an equal value) applies immediately and cancels any pending
// change for the same key. An increase, or a removal (nil value), becomes
// pending for Config.LimitIncreaseDelay. While a change is pending, further
// increases or removals are rejected with RG_RESTRICTION_ACTIVE; a decrease is
// still accepted and supersedes the pending change. The second return value
// reports whether the change is pending. While an active self-exclusion exists
// every new limit change is rejected with RG_RESTRICTION_ACTIVE (spec §5).
func (s *Service) SetLimit(ctx context.Context, tenantID, userID, currency string, kind Kind, period Period, value *int64, actor string) (PendingLimit, bool, error) {
	if err := validateIdentity(tenantID, userID, currency); err != nil {
		return PendingLimit{}, false, err
	}
	if err := validateActor(actor); err != nil {
		return PendingLimit{}, false, err
	}
	if err := validateLimit(kind, period, value); err != nil {
		return PendingLimit{}, false, err
	}

	var (
		result  PendingLimit
		pending bool
	)
	err := s.withUserTx(ctx, tenantID, userID, func(tx pgx.Tx) error {
		// The clock is read only after the lock is held, like createRestriction:
		// a self-exclusion committed while this caller waited on the lock must be
		// visible to the check below, which a pre-lock instant would miss.
		now := s.now()
		excluded, err := selfExclusionActive(ctx, tx, tenantID, userID, now)
		if err != nil {
			return err
		}
		if excluded {
			return restrictionActive("user is self-excluded; limits cannot be changed")
		}
		current, err := currentLimitValue(ctx, tx, tenantID, userID, currency, kind, period)
		if err != nil {
			return err
		}
		existing, err := pendingLimitChange(ctx, tx, tenantID, userID, currency, kind, period)
		if err != nil {
			return err
		}

		if current == nil {
			if value == nil {
				return invalidLimit("no %d/%d limit is set for %s", kind, period, currency)
			}
			// A pending change can only outlive its setting after manual data
			// surgery; drop it so the new immediate value is not overwritten.
			if existing != nil {
				if _, err := cancelPendingLimitChangeWithAudit(ctx, tx, tenantID, userID, existing,
					actor, actorRolePlayer, "", "setting_recreated", now); err != nil {
					return err
				}
			}
			if err := applyLimitSetting(ctx, tx, tenantID, userID, currency, kind, period, value, now); err != nil {
				return err
			}
			if err := insertLimitChange(ctx, tx, tenantID, userID, limitChange{
				ID: ulid.Make().String(), Currency: currency, Kind: kind, Period: period,
				Value: value, RequestedAt: now, EffectiveAt: now,
			}, limitChangeApplied, actor); err != nil {
				return err
			}
			return auditLimit(ctx, tx, tenantID, userID, actionLimitSet, actor, actorRolePlayer, "", now, map[string]any{
				"currency": currency, "kind": kind, "period": period, "value": value,
				"previous": nil, "status": limitChangeApplied,
			})
		}

		if value != nil && *value <= *current {
			// Decrease or equal: apply at once and supersede any pending change.
			if existing != nil {
				if _, err := cancelPendingLimitChangeWithAudit(ctx, tx, tenantID, userID, existing,
					actor, actorRolePlayer, "", "superseded_by_decrease", now); err != nil {
					return err
				}
			}
			if err := applyLimitSetting(ctx, tx, tenantID, userID, currency, kind, period, value, now); err != nil {
				return err
			}
			if err := insertLimitChange(ctx, tx, tenantID, userID, limitChange{
				ID: ulid.Make().String(), Currency: currency, Kind: kind, Period: period,
				Value: value, RequestedAt: now, EffectiveAt: now,
			}, limitChangeApplied, actor); err != nil {
				return err
			}
			return auditLimit(ctx, tx, tenantID, userID, actionLimitSet, actor, actorRolePlayer, "", now, map[string]any{
				"currency": currency, "kind": kind, "period": period, "value": value,
				"previous": *current, "status": limitChangeApplied,
			})
		}

		// Increase or removal: only one may be pending per key.
		if existing != nil {
			return restrictionActive("a limit change is already pending for this limit")
		}
		change := limitChange{
			ID: ulid.Make().String(), Currency: currency, Kind: kind, Period: period,
			Value: value, RequestedAt: now, EffectiveAt: now.Add(s.cfg.LimitIncreaseDelay),
		}
		if err := insertLimitChange(ctx, tx, tenantID, userID, change, limitChangePending, actor); err != nil {
			return err
		}
		result = PendingLimit{
			ID: change.ID, Kind: kind, Period: period, Value: value, EffectiveAt: change.EffectiveAt,
		}
		pending = true
		return auditLimit(ctx, tx, tenantID, userID, actionLimitChangeRequested, actor, actorRolePlayer, "", now, map[string]any{
			"change_id": change.ID, "currency": currency, "kind": kind, "period": period,
			"value": value, "previous": *current, "effective_at": change.EffectiveAt,
		})
	})
	if err != nil {
		return PendingLimit{}, false, err
	}
	return result, pending, nil
}

// CancelLimitChange cancels a pending change owned by the tenant and user. A
// missing change returns ErrLimitChangeNotFound; a change that is already
// applied or canceled returns ErrInvalidLimit. While an active self-exclusion
// exists the cancellation is rejected with RG_RESTRICTION_ACTIVE (spec §5).
func (s *Service) CancelLimitChange(ctx context.Context, tenantID, userID, changeID, actor string) error {
	if err := validateIdentity(tenantID, userID, "n/a"); err != nil {
		return err
	}
	if err := validateActor(actor); err != nil {
		return err
	}
	if changeID == "" {
		return invalidLimit("change id is required")
	}

	return s.withUserTx(ctx, tenantID, userID, func(tx pgx.Tx) error {
		// Post-lock clock, so an exclusion committed while this caller waited on
		// the lock is seen instead of being hidden behind a stale instant.
		now := s.now()
		excluded, err := selfExclusionActive(ctx, tx, tenantID, userID, now)
		if err != nil {
			return err
		}
		if excluded {
			return restrictionActive("user is self-excluded; limits cannot be changed")
		}
		var (
			change limitChange
			status int16
		)
		err = tx.QueryRow(ctx, `SELECT id, currency, kind, period, value, requested_at, effective_at, status
			FROM rg_limit_changes
			WHERE id=$1 AND tenant_id=$2 AND user_id=$3
			FOR UPDATE`, changeID, tenantID, userID).
			Scan(&change.ID, &change.Currency, &change.Kind, &change.Period, &change.Value,
				&change.RequestedAt, &change.EffectiveAt, &status)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: %s", ErrLimitChangeNotFound, changeID)
		}
		if err != nil {
			return fmt.Errorf("responsible: read limit change: %w", err)
		}
		if status != limitChangePending {
			return invalidLimit("limit change %s is not pending (status %d)", changeID, status)
		}
		observed, err := cancelPendingLimitChangeWithAudit(ctx, tx, tenantID, userID, &change,
			actor, actorRolePlayer, "", "", now)
		if err != nil {
			return err
		}
		if observed != limitChangeCanceled {
			return invalidLimit("limit change %s is not pending (status %d)", changeID, observed)
		}
		return nil
	})
}

// dueLimitChangeBatch caps how many due changes one applier pass selects. Each
// row is applied in its own transaction so one bad row cannot roll back the
// changes that already went through.
const dueLimitChangeBatch = 100

// ApplyDueLimitChanges applies every pending change whose effective_at has
// passed according to the service clock. Each change is applied exactly once and
// takes the per-user advisory lock, so a concurrent decrease or cancellation
// either wins the race cleanly or observes the applied change. It returns the
// number of changes applied.
//
// A row-level failure is logged and skipped, leaving that row pending, so one
// poison row cannot stall every other user's due increases. Only a
// connection-level failure aborts the pass.
func (s *Service) ApplyDueLimitChanges(ctx context.Context) (int, error) {
	now := s.now()
	applied := 0
	for {
		ids, err := s.dueLimitChangeIDs(ctx, now)
		if err != nil {
			return applied, err
		}
		if len(ids) == 0 {
			return applied, nil
		}
		before := applied
		for _, id := range ids {
			ok, err := s.applyDueLimitChange(ctx, id, now)
			if err != nil {
				if connectionLevelError(err) {
					return applied, err
				}
				// A row-level failure is logged and skipped. Aborting here would
				// stall every other user's due increases forever: the next tick
				// re-selects the same ORDER BY effective_at, id batch and hits
				// the same poison row first. The row's own transaction rolled
				// back, so it stays pending for an operator to repair.
				slog.Default().WarnContext(ctx, "responsible: skipping due limit change",
					"change_id", id, "error", err)
				continue
			}
			if ok {
				applied++
			}
		}
		// Stop when nothing in this batch could be applied (all rows were taken
		// by another applier or cancelled) or the batch was not full.
		if applied == before || len(ids) < dueLimitChangeBatch {
			return applied, nil
		}
	}
}

// connectionLevelError reports whether err means the connection carrying the
// pass is gone, so no further row can be read or written and the pass must abort.
// Everything else is a failure of one row - a constraint violation, a
// serialization conflict, a malformed audit payload - and is skipped instead.
func connectionLevelError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, pgx.ErrTxClosed) || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
		return true
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		// SQLSTATE class 08 is a connection exception; 57P01/57P02/57P03 are
		// admin shutdown, crash shutdown and "cannot connect now". Every other
		// server error describes the statement, not the session.
		return strings.HasPrefix(pgErr.Code, "08") ||
			pgErr.Code == "57P01" || pgErr.Code == "57P02" || pgErr.Code == "57P03"
	}
	var connectErr *pgconn.ConnectError
	if errors.As(err, &connectErr) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

// dueLimitChangeIDs lists due pending change ids in effective order.
func (s *Service) dueLimitChangeIDs(ctx context.Context, now time.Time) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT id FROM rg_limit_changes
		WHERE status=$1 AND effective_at <= $2
		ORDER BY effective_at, id
		LIMIT $3`, limitChangePending, now, dueLimitChangeBatch)
	if err != nil {
		return nil, fmt.Errorf("responsible: select due limit changes: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("responsible: scan due limit change: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("responsible: iterate due limit changes: %w", err)
	}
	return ids, nil
}

// applyDueLimitChange applies one due change in its own transaction. It reports
// whether the change was applied; a row that is no longer pending or no longer
// due is left to its owner and reported as not applied.
func (s *Service) applyDueLimitChange(ctx context.Context, changeID string, now time.Time) (bool, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return false, fmt.Errorf("responsible: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		tenantID, userID string
		change           limitChange
	)
	err = tx.QueryRow(ctx, `SELECT tenant_id, user_id, currency, kind, period, value, requested_at, effective_at
		FROM rg_limit_changes
		WHERE id=$1 AND status=$2`, changeID, limitChangePending).
		Scan(&tenantID, &userID, &change.Currency, &change.Kind, &change.Period, &change.Value,
			&change.RequestedAt, &change.EffectiveAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("responsible: read due limit change: %w", err)
	}
	change.ID = changeID

	// The same per-user lock every player/admin limit write takes. Without it a
	// decrease can read this row as pending, lose the race to this applier and
	// still write a cancellation audit for a change that actually applied.
	if err := lockUser(ctx, tx, tenantID, userID); err != nil {
		return false, err
	}

	// Re-check status and due time under the lock; RowsAffected is the authority
	// because a cancellation may have won the lock first.
	tag, err := tx.Exec(ctx, `UPDATE rg_limit_changes SET status=$4
		WHERE id=$1 AND tenant_id=$2 AND user_id=$3 AND status=$5 AND effective_at <= $6`,
		changeID, tenantID, userID, limitChangeApplied, limitChangePending, now)
	if err != nil {
		return false, fmt.Errorf("responsible: mark limit change applied: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return false, nil
	}
	if err := applyLimitSetting(ctx, tx, tenantID, userID, change.Currency,
		change.Kind, change.Period, change.Value, now); err != nil {
		return false, err
	}
	if err := auditLimit(ctx, tx, tenantID, userID, actionLimitChangeApplied,
		actorRoleSystem, actorRoleSystem, "", now, map[string]any{
			"change_id": change.ID, "currency": change.Currency, "kind": change.Kind,
			"period": change.Period, "value": change.Value, "effective_at": change.EffectiveAt,
		}); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("responsible: commit: %w", err)
	}
	return true, nil
}

// AdminSetLimit applies an operator limit change immediately, but only in the
// protective direction (spec §1): setting a limit where none is active, or
// lowering (or equaling) the active value. Raising an active limit or removing
// it (nil value) relaxes protection and is rejected with
// RG_ADMIN_RELAX_FORBIDDEN, so an operator cannot borrow the "remove first,
// then raise" detour. Removing a key with no active limit is structurally
// invalid and rejected with ErrInvalidLimit, mirroring the player-side removal
// of a missing limit. An accepted change cancels any pending change for the
// same key; a rejected one writes nothing, leaving pending rows untouched.
// While the user has an active self-exclusion every modification is rejected
// first with RG_RESTRICTION_ACTIVE. ip is the admin client address recorded
// in the audit trail.
func (s *Service) AdminSetLimit(ctx context.Context, tenantID, userID, currency string, kind Kind, period Period, value *int64, actor, ip string) error {
	if err := validateIdentity(tenantID, userID, currency); err != nil {
		return err
	}
	if err := validateActor(actor); err != nil {
		return err
	}
	if err := validateLimit(kind, period, value); err != nil {
		return err
	}

	return s.withUserTx(ctx, tenantID, userID, func(tx pgx.Tx) error {
		// Post-lock clock, so an exclusion committed while this caller waited on
		// the lock is seen instead of being hidden behind a stale instant.
		now := s.now()
		excluded, err := selfExclusionActive(ctx, tx, tenantID, userID, now)
		if err != nil {
			return err
		}
		if excluded {
			return restrictionActive("user is self-excluded; limits cannot be changed")
		}

		current, err := currentLimitValue(ctx, tx, tenantID, userID, currency, kind, period)
		if err != nil {
			return err
		}
		if value == nil {
			if current == nil {
				return invalidLimit("no %d/%d limit is set for %s", kind, period, currency)
			}
			return adminRelaxForbidden("an operator cannot remove the active %d/%d limit for %s; only a decrease is allowed", kind, period, currency)
		}
		if current != nil && *value > *current {
			return adminRelaxForbidden("an operator cannot raise the active %d/%d limit for %s from %d; only a decrease is allowed", kind, period, currency, *current)
		}

		existing, err := pendingLimitChange(ctx, tx, tenantID, userID, currency, kind, period)
		if err != nil {
			return err
		}
		if existing != nil {
			if _, err := cancelPendingLimitChangeWithAudit(ctx, tx, tenantID, userID, existing,
				actor, actorRoleAdmin, ip, "admin_override", now); err != nil {
				return err
			}
		}

		if err := applyLimitSetting(ctx, tx, tenantID, userID, currency, kind, period, value, now); err != nil {
			return err
		}
		if err := insertLimitChange(ctx, tx, tenantID, userID, limitChange{
			ID: ulid.Make().String(), Currency: currency, Kind: kind, Period: period,
			Value: value, RequestedAt: now, EffectiveAt: now,
		}, limitChangeApplied, actor); err != nil {
			return err
		}
		detail := map[string]any{
			"currency": currency, "kind": kind, "period": period, "value": value,
			"status": limitChangeApplied,
		}
		if current != nil {
			detail["previous"] = *current
		} else {
			detail["previous"] = nil
		}
		return auditLimit(ctx, tx, tenantID, userID, actionLimitAdminSet, actor, actorRoleAdmin, ip, now, detail)
	})
}

// currentLimitValue returns the stored value for a limit key, or nil when no
// setting exists.
func currentLimitValue(ctx context.Context, tx pgx.Tx, tenantID, userID, currency string, kind Kind, period Period) (*int64, error) {
	var value int64
	err := tx.QueryRow(ctx, `SELECT value FROM rg_limit_settings
		WHERE tenant_id=$1 AND user_id=$2 AND currency=$3 AND kind=$4 AND period=$5`,
		tenantID, userID, currency, int16(kind), int16(period)).Scan(&value)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("responsible: read limit setting: %w", err)
	}
	return &value, nil
}

// pendingLimitChange returns the pending change for a limit key, or nil.
func pendingLimitChange(ctx context.Context, tx pgx.Tx, tenantID, userID, currency string, kind Kind, period Period) (*limitChange, error) {
	var change limitChange
	err := tx.QueryRow(ctx, `SELECT id, currency, kind, period, value, requested_at, effective_at
		FROM rg_limit_changes
		WHERE tenant_id=$1 AND user_id=$2 AND currency=$3 AND kind=$4 AND period=$5 AND status=$6`,
		tenantID, userID, currency, int16(kind), int16(period), limitChangePending).
		Scan(&change.ID, &change.Currency, &change.Kind, &change.Period, &change.Value,
			&change.RequestedAt, &change.EffectiveAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("responsible: read pending limit change: %w", err)
	}
	return &change, nil
}

// applyLimitSetting upserts the setting for a key, or deletes it when value is
// nil (limit removed).
func applyLimitSetting(ctx context.Context, tx pgx.Tx, tenantID, userID, currency string, kind Kind, period Period, value *int64, now time.Time) error {
	if value == nil {
		if _, err := tx.Exec(ctx, `DELETE FROM rg_limit_settings
			WHERE tenant_id=$1 AND user_id=$2 AND currency=$3 AND kind=$4 AND period=$5`,
			tenantID, userID, currency, int16(kind), int16(period)); err != nil {
			return fmt.Errorf("responsible: delete limit setting: %w", err)
		}
		return nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO rg_limit_settings
			(tenant_id, user_id, currency, kind, period, value, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (tenant_id, user_id, currency, kind, period)
		DO UPDATE SET value=EXCLUDED.value, updated_at=EXCLUDED.updated_at`,
		tenantID, userID, currency, int16(kind), int16(period), *value, now); err != nil {
		return fmt.Errorf("responsible: upsert limit setting: %w", err)
	}
	return nil
}

// insertLimitChange writes a rg_limit_changes row with the given status.
func insertLimitChange(ctx context.Context, tx pgx.Tx, tenantID, userID string, change limitChange, status int16, requestedBy string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO rg_limit_changes
			(id, tenant_id, user_id, currency, kind, period, value, requested_at, effective_at, status, requested_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		change.ID, tenantID, userID, change.Currency, int16(change.Kind), int16(change.Period),
		change.Value, change.RequestedAt, change.EffectiveAt, status, requestedBy); err != nil {
		return fmt.Errorf("responsible: insert limit change: %w", err)
	}
	return nil
}

// cancelPendingLimitChange flips a pending change to canceled, scoped by
// tenant and user as well as id. It reports whether the row was still pending:
// false means the applier or another caller already moved it.
func cancelPendingLimitChange(ctx context.Context, tx pgx.Tx, tenantID, userID, changeID string) (bool, error) {
	tag, err := tx.Exec(ctx, `UPDATE rg_limit_changes SET status=$4
		WHERE id=$1 AND tenant_id=$2 AND user_id=$3 AND status=$5`,
		changeID, tenantID, userID, limitChangeCanceled, limitChangePending)
	if err != nil {
		return false, fmt.Errorf("responsible: cancel limit change: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// limitChangeStatus reads the current status of a change owned by the tenant
// and user.
func limitChangeStatus(ctx context.Context, tx pgx.Tx, tenantID, userID, changeID string) (int16, error) {
	var status int16
	err := tx.QueryRow(ctx, `SELECT status FROM rg_limit_changes
		WHERE id=$1 AND tenant_id=$2 AND user_id=$3`, changeID, tenantID, userID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("%w: %s", ErrLimitChangeNotFound, changeID)
	}
	if err != nil {
		return 0, fmt.Errorf("responsible: read limit change status: %w", err)
	}
	return status, nil
}

// cancelPendingLimitChangeWithAudit cancels a pending change and appends the
// cancellation audit, returning the status observed for the row. When the
// UPDATE no longer matches a pending row - typically because the scheduler
// applied the change first - the status is re-read and no cancellation audit is
// written, so an applied change is never misreported as canceled.
func cancelPendingLimitChangeWithAudit(ctx context.Context, tx pgx.Tx, tenantID, userID string, change *limitChange, actor, role, ip, reason string, now time.Time) (int16, error) {
	canceled, err := cancelPendingLimitChange(ctx, tx, tenantID, userID, change.ID)
	if err != nil {
		return 0, err
	}
	if !canceled {
		return limitChangeStatus(ctx, tx, tenantID, userID, change.ID)
	}
	detail := map[string]any{
		"change_id": change.ID, "currency": change.Currency, "kind": change.Kind,
		"period": change.Period, "value": change.Value, "effective_at": change.EffectiveAt,
	}
	if reason != "" {
		detail["reason"] = reason
	}
	if err := auditLimit(ctx, tx, tenantID, userID, actionLimitChangeCanceled, actor, role, ip, now, detail); err != nil {
		return 0, err
	}
	return limitChangeCanceled, nil
}

// selfExclusionActive reports whether the user has a self-exclusion covering
// now.
func selfExclusionActive(ctx context.Context, q restrictionQuerier, tenantID, userID string, now time.Time) (bool, error) {
	var active bool
	err := q.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM rg_restrictions
			WHERE tenant_id=$1 AND user_id=$2 AND kind=$3
			  AND starts_at <= $4 AND (ends_at IS NULL OR ends_at > $4))`,
		tenantID, userID, restrictionSelfExclude, now).Scan(&active)
	if err != nil {
		return false, fmt.Errorf("responsible: read restrictions: %w", err)
	}
	return active, nil
}

// auditLimit appends a rg_events row using the service clock. ip is the client
// address for operator actions; player and system events pass an empty string.
func auditLimit(ctx context.Context, tx pgx.Tx, tenantID, userID, action, actor, role, ip string, now time.Time, detail map[string]any) error {
	raw, err := json.Marshal(detail)
	if err != nil {
		return fmt.Errorf("responsible: marshal audit detail: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO rg_events
			(tenant_id, user_id, action, detail, actor, actor_role, ip, created_at)
		VALUES ($1, $2, $3, $4::jsonb, $5, $6, $7, $8)`,
		tenantID, userID, action, string(raw), actor, role, ip, now); err != nil {
		return fmt.Errorf("responsible: write audit event: %w", err)
	}
	return nil
}
