package responsible

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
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

// PendingLimit describes a limit change that takes effect later.
type PendingLimit struct {
	ID          string
	Kind        Kind
	Period      Period
	Value       *int64
	EffectiveAt time.Time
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
// reports whether the change is pending.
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

	now := s.now()
	var (
		result  PendingLimit
		pending bool
	)
	err := s.withUserTx(ctx, tenantID, userID, func(tx pgx.Tx) error {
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
				if err := markLimitChangeCanceled(ctx, tx, tenantID, existing.ID); err != nil {
					return err
				}
				if err := auditLimit(ctx, tx, tenantID, userID, actionLimitChangeCanceled, actor, actorRolePlayer, now, map[string]any{
					"change_id": existing.ID, "currency": currency, "kind": kind, "period": period,
					"value": existing.Value, "effective_at": existing.EffectiveAt, "reason": "setting_recreated",
				}); err != nil {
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
			return auditLimit(ctx, tx, tenantID, userID, actionLimitSet, actor, actorRolePlayer, now, map[string]any{
				"currency": currency, "kind": kind, "period": period, "value": value,
				"previous": nil, "status": limitChangeApplied,
			})
		}

		if value != nil && *value <= *current {
			// Decrease or equal: apply at once and supersede any pending change.
			if existing != nil {
				if err := markLimitChangeCanceled(ctx, tx, tenantID, existing.ID); err != nil {
					return err
				}
				if err := auditLimit(ctx, tx, tenantID, userID, actionLimitChangeCanceled, actor, actorRolePlayer, now, map[string]any{
					"change_id": existing.ID, "currency": currency, "kind": kind, "period": period,
					"value": existing.Value, "effective_at": existing.EffectiveAt, "reason": "superseded_by_decrease",
				}); err != nil {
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
			return auditLimit(ctx, tx, tenantID, userID, actionLimitSet, actor, actorRolePlayer, now, map[string]any{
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
		return auditLimit(ctx, tx, tenantID, userID, actionLimitChangeRequested, actor, actorRolePlayer, now, map[string]any{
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
// applied or canceled returns ErrInvalidLimit.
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

	now := s.now()
	return s.withUserTx(ctx, tenantID, userID, func(tx pgx.Tx) error {
		var (
			change limitChange
			status int16
		)
		err := tx.QueryRow(ctx, `SELECT id, currency, kind, period, value, requested_at, effective_at, status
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
		if err := markLimitChangeCanceled(ctx, tx, tenantID, changeID); err != nil {
			return err
		}
		return auditLimit(ctx, tx, tenantID, userID, actionLimitChangeCanceled, actor, actorRolePlayer, now, map[string]any{
			"change_id": change.ID, "currency": change.Currency, "kind": change.Kind,
			"period": change.Period, "value": change.Value, "effective_at": change.EffectiveAt,
		})
	})
}

// ApplyDueLimitChanges applies every pending change whose effective_at has
// passed according to the service clock. Each change is applied exactly once;
// concurrent callers skip locked rows. It returns the number of changes applied.
func (s *Service) ApplyDueLimitChanges(ctx context.Context) (int, error) {
	now := s.now()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return 0, fmt.Errorf("responsible: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	rows, err := tx.Query(ctx, `SELECT id, tenant_id, user_id, currency, kind, period, value
		FROM rg_limit_changes
		WHERE status=$1 AND effective_at <= $2
		ORDER BY effective_at, id
		FOR UPDATE SKIP LOCKED`, limitChangePending, now)
	if err != nil {
		return 0, fmt.Errorf("responsible: select due limit changes: %w", err)
	}
	type dueChange struct {
		tenantID, userID string
		change           limitChange
	}
	var due []dueChange
	for rows.Next() {
		var d dueChange
		if err := rows.Scan(&d.change.ID, &d.tenantID, &d.userID, &d.change.Currency,
			&d.change.Kind, &d.change.Period, &d.change.Value); err != nil {
			rows.Close()
			return 0, fmt.Errorf("responsible: scan due limit change: %w", err)
		}
		due = append(due, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("responsible: iterate due limit changes: %w", err)
	}

	applied := 0
	for _, d := range due {
		// Mark first: a concurrent cancellation then waits for this row and
		// observes the applied status instead of overwriting it.
		tag, err := tx.Exec(ctx, `UPDATE rg_limit_changes SET status=$3
			WHERE id=$1 AND tenant_id=$2 AND status=$4`,
			d.change.ID, d.tenantID, limitChangeApplied, limitChangePending)
		if err != nil {
			return 0, fmt.Errorf("responsible: mark limit change applied: %w", err)
		}
		if tag.RowsAffected() != 1 {
			continue
		}
		if err := applyLimitSetting(ctx, tx, d.tenantID, d.userID, d.change.Currency,
			d.change.Kind, d.change.Period, d.change.Value, now); err != nil {
			return 0, err
		}
		if err := auditLimit(ctx, tx, d.tenantID, d.userID, actionLimitChangeApplied,
			actorRoleSystem, actorRoleSystem, now, map[string]any{
				"change_id": d.change.ID, "currency": d.change.Currency, "kind": d.change.Kind,
				"period": d.change.Period, "value": d.change.Value, "effective_at": d.change.EffectiveAt,
			}); err != nil {
			return 0, err
		}
		applied++
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("responsible: commit: %w", err)
	}
	return applied, nil
}

// AdminSetLimit applies an operator limit change immediately, regardless of
// direction, cancelling any pending change for the same key. It is rejected
// with RG_RESTRICTION_ACTIVE while the user has an active self-exclusion.
func (s *Service) AdminSetLimit(ctx context.Context, tenantID, userID, currency string, kind Kind, period Period, value *int64, actor string) error {
	if err := validateIdentity(tenantID, userID, currency); err != nil {
		return err
	}
	if err := validateActor(actor); err != nil {
		return err
	}
	if err := validateLimit(kind, period, value); err != nil {
		return err
	}

	now := s.now()
	return s.withUserTx(ctx, tenantID, userID, func(tx pgx.Tx) error {
		excluded, err := selfExclusionActive(ctx, tx, tenantID, userID, now)
		if err != nil {
			return err
		}
		if excluded {
			return restrictionActive("user is self-excluded; limits cannot be changed")
		}

		existing, err := pendingLimitChange(ctx, tx, tenantID, userID, currency, kind, period)
		if err != nil {
			return err
		}
		if existing != nil {
			if err := markLimitChangeCanceled(ctx, tx, tenantID, existing.ID); err != nil {
				return err
			}
			if err := auditLimit(ctx, tx, tenantID, userID, actionLimitChangeCanceled, actor, actorRoleAdmin, now, map[string]any{
				"change_id": existing.ID, "currency": currency, "kind": kind, "period": period,
				"value": existing.Value, "effective_at": existing.EffectiveAt, "reason": "admin_override",
			}); err != nil {
				return err
			}
		}

		current, err := currentLimitValue(ctx, tx, tenantID, userID, currency, kind, period)
		if err != nil {
			return err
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
		return auditLimit(ctx, tx, tenantID, userID, actionLimitAdminSet, actor, actorRoleAdmin, now, detail)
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

// markLimitChangeCanceled flips a pending change to canceled.
func markLimitChangeCanceled(ctx context.Context, tx pgx.Tx, tenantID, changeID string) error {
	if _, err := tx.Exec(ctx, `UPDATE rg_limit_changes SET status=$3
		WHERE id=$1 AND tenant_id=$2 AND status=$4`,
		changeID, tenantID, limitChangeCanceled, limitChangePending); err != nil {
		return fmt.Errorf("responsible: cancel limit change: %w", err)
	}
	return nil
}

// selfExclusionActive reports whether the user has a self-exclusion covering
// now.
func selfExclusionActive(ctx context.Context, tx pgx.Tx, tenantID, userID string, now time.Time) (bool, error) {
	var active bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM rg_restrictions
			WHERE tenant_id=$1 AND user_id=$2 AND kind=$3
			  AND starts_at <= $4 AND (ends_at IS NULL OR ends_at > $4))`,
		tenantID, userID, restrictionSelfExclude, now).Scan(&active)
	if err != nil {
		return false, fmt.Errorf("responsible: read restrictions: %w", err)
	}
	return active, nil
}

// auditLimit appends a rg_events row using the service clock.
func auditLimit(ctx context.Context, tx pgx.Tx, tenantID, userID, action, actor, role string, now time.Time, detail map[string]any) error {
	raw, err := json.Marshal(detail)
	if err != nil {
		return fmt.Errorf("responsible: marshal audit detail: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO rg_events
			(tenant_id, user_id, action, detail, actor, actor_role, created_at)
		VALUES ($1, $2, $3, $4::jsonb, $5, $6, $7)`,
		tenantID, userID, action, string(raw), actor, role, now); err != nil {
		return fmt.Errorf("responsible: write audit event: %w", err)
	}
	return nil
}
