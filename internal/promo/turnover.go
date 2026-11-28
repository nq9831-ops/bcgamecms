package promo

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"bcgame/internal/ledger"
)

// AccrueTurnover applies one bet to the first eligible grant in FIFO order. The
// accrual commits before Release starts; excess stake is deliberately discarded
// rather than spilled into another grant.
//
// Delivery is exactly-once per (tenant, bet): the event row inserted in the
// same transaction makes a redelivered bet a no-op that only retries an
// unfinished release, so callers may deliver at-least-once.
func (s *Store) AccrueTurnover(ctx context.Context, lg *ledger.Store, tenantID, userID, betID string, stakeMinor int64) ([]Grant, error) {
	if err := validateTurnoverArgs(lg, tenantID, userID, betID, stakeMinor); err != nil {
		return nil, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("promo: begin turnover accrual: %w", err)
	}
	defer tx.Rollback(ctx)

	// Deposit evaluation uses the same tenant/user lock, but no local
	// transaction is retained while either flow calls the ledger.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1 || chr(31) || $2, 17))`, tenantID, userID); err != nil {
		return nil, fmt.Errorf("promo: lock turnover user: %w", err)
	}

	redelivered, err := registerTurnoverEvent(ctx, tx, tenantID, userID, betID, stakeMinor)
	if err != nil {
		return nil, err
	}

	grant, required, accrued, err := lockFirstWagering(ctx, tx, tenantID, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("promo: commit empty turnover accrual: %w", err)
		}
		return []Grant{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("promo: select turnover grant: %w", err)
	}

	if redelivered {
		// The stake was already applied by the original delivery. Only a
		// requirement that is met but not yet released (earlier ledger outage)
		// still has work to do.
		if accrued < required {
			if err := tx.Commit(ctx); err != nil {
				return nil, fmt.Errorf("promo: commit redelivered turnover: %w", err)
			}
			return []Grant{}, nil
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("promo: commit redelivered turnover: %w", err)
		}
		released, err := s.release(ctx, lg, tenantID, userID, grant.ID)
		if err != nil {
			return []Grant{}, err
		}
		if released {
			return []Grant{grant}, nil
		}
		return []Grant{}, nil
	}

	// Both operands are non-negative and accrued <= required. Capping the stake
	// before addition keeps next <= required even when stake is math.MaxInt64.
	remaining := required - accrued
	applied := stakeMinor
	if applied > remaining {
		applied = remaining
	}
	next := accrued + applied
	if applied != 0 {
		tag, err := tx.Exec(ctx, `
			UPDATE promo_wagering
			SET accrued_minor=$2,updated_at=clock_timestamp()
			WHERE grant_id=$1 AND status=$3 AND accrued_minor=$4`,
			grant.ID, next, WageringStatusActive, accrued)
		if err != nil {
			return nil, fmt.Errorf("promo: accrue grant %s: %w", grant.ID, err)
		}
		if tag.RowsAffected() != 1 {
			return nil, fmt.Errorf("promo: accrue grant %s: wagering changed while locked", grant.ID)
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE promo_turnover_events SET grant_id=$3,applied_minor=$4
		WHERE tenant_id=$1 AND bet_id=$2`, tenantID, betID, grant.ID, applied); err != nil {
		return nil, fmt.Errorf("promo: record turnover application for bet %s: %w", betID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("promo: commit turnover accrual for grant %s: %w", grant.ID, err)
	}

	released := make([]Grant, 0, 1)
	if next < required {
		return released, nil
	}
	completed, err := s.release(ctx, lg, tenantID, userID, grant.ID)
	if err != nil {
		return released, err
	}
	if completed {
		released = append(released, grant)
	}
	return released, nil
}

func lockFirstWagering(ctx context.Context, tx pgx.Tx, tenantID, userID string) (Grant, int64, int64, error) {
	var grant Grant
	var required, accrued int64
	err := tx.QueryRow(ctx, `
		SELECT g.id,g.tenant_id,g.user_id,g.campaign_id,g.coupon_id,g.reward_minor,g.currency,g.status,
			g.idempotency_key,g.journal_no,g.expire_at,g.issued_at,w.required_minor,w.accrued_minor
		FROM promo_grants g JOIN promo_wagering w ON w.grant_id=g.id
		WHERE g.tenant_id=$1 AND g.user_id=$2 AND g.status=$3
			AND g.expire_at>clock_timestamp() AND w.status=$4
		ORDER BY g.expire_at,g.id
		LIMIT 1
		FOR UPDATE OF g,w`, tenantID, userID, GrantStatusIssued, WageringStatusActive).
		Scan(&grant.ID, &grant.TenantID, &grant.UserID, &grant.CampaignID, &grant.CouponID,
			&grant.RewardMinor, &grant.Currency, &grant.Status, &grant.IdempotencyKey,
			&grant.JournalNo, &grant.ExpireAt, &grant.IssuedAt, &required, &accrued)
	if err != nil {
		return Grant{}, 0, 0, err
	}
	grant.ExpireAt = grant.ExpireAt.UTC()
	if grant.IssuedAt != nil {
		issuedAt := grant.IssuedAt.UTC()
		grant.IssuedAt = &issuedAt
	}
	return grant, required, accrued, nil
}

// Release moves a fully wagered grant from bonus_locked to available. Completed
// wagering is an idempotent success, including when another caller completed it.
func (s *Store) Release(ctx context.Context, lg *ledger.Store, tenantID, userID, grantID string) error {
	if err := validateReleaseArgs(lg, tenantID, userID, grantID); err != nil {
		return err
	}
	_, err := s.release(ctx, lg, tenantID, userID, grantID)
	return err
}

// release returns true only when this call advances wagering to completed.
// That lets AccrueTurnover avoid reporting a release won by a concurrent caller.
func (s *Store) release(ctx context.Context, lg *ledger.Store, tenantID, userID, grantID string) (bool, error) {
	if err := validateReleaseArgs(lg, tenantID, userID, grantID); err != nil {
		return false, err
	}
	grant, required, accrued, status, err := s.loadReleaseForUpdate(ctx, tenantID, userID, grantID)
	if err != nil {
		return false, err
	}
	if status == WageringStatusCompleted {
		return false, nil
	}
	if accrued < required {
		return false, fmt.Errorf("%w: grant %s accrued %d of %d", ErrWageringIncomplete, grantID, accrued, required)
	}

	journalNo := releaseJournalNo(grantID)
	exists, err := lg.JournalExists(ctx, journalNo)
	if err != nil {
		return false, fmt.Errorf("%w: check release journal %s: %w", ErrLedgerUnavailable, journalNo, err)
	}
	if !exists {
		walletID, err := lg.CreateAccount(ctx, grant.TenantID, grant.UserID, grant.Currency)
		if err != nil {
			return false, fmt.Errorf("%w: create wallet for release %s: %w", ErrLedgerUnavailable, grantID, err)
		}
		_, postErr := lg.Post(ctx, ledger.PostParams{
			TenantID: grant.TenantID, JournalNo: journalNo, BizType: "bonus", BizRef: grantID,
			Currency: grant.Currency, OperatorType: 1, OperatorID: "promo", Memo: "promo wagering release",
			Entries: []ledger.Entry{
				{AccountID: walletID, Bucket: 4, Direction: "D", Amount: grant.RewardMinor},
				{AccountID: walletID, Bucket: 1, Direction: "C", Amount: grant.RewardMinor},
			},
		})
		if postErr != nil {
			// Post may have committed before its caller observed an error. Only a
			// successful absence check proves that retrying is necessary.
			exists, checkErr := lg.JournalExists(ctx, journalNo)
			if checkErr != nil {
				return false, fmt.Errorf("%w: reconcile release journal %s after post failure (%v): %w", ErrLedgerUnavailable, journalNo, postErr, checkErr)
			}
			if !exists {
				return false, fmt.Errorf("%w: post release %s: %w", ErrLedgerUnavailable, grantID, postErr)
			}
		}
	}
	return s.markWageringReleased(ctx, grantID, journalNo)
}

func (s *Store) loadReleaseForUpdate(ctx context.Context, tenantID, userID, grantID string) (Grant, int64, int64, int16, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Grant{}, 0, 0, 0, fmt.Errorf("promo: begin release read: %w", err)
	}
	defer tx.Rollback(ctx)

	var grant Grant
	var required, accrued int64
	var status int16
	err = tx.QueryRow(ctx, `
		SELECT g.id,g.tenant_id,g.user_id,g.campaign_id,g.coupon_id,g.reward_minor,g.currency,g.status,
			g.idempotency_key,g.journal_no,g.expire_at,g.issued_at,w.required_minor,w.accrued_minor,w.status
		FROM promo_grants g JOIN promo_wagering w ON w.grant_id=g.id
		WHERE g.id=$1
		FOR UPDATE OF w`, grantID).
		Scan(&grant.ID, &grant.TenantID, &grant.UserID, &grant.CampaignID, &grant.CouponID,
			&grant.RewardMinor, &grant.Currency, &grant.Status, &grant.IdempotencyKey,
			&grant.JournalNo, &grant.ExpireAt, &grant.IssuedAt, &required, &accrued, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return Grant{}, 0, 0, 0, fmt.Errorf("promo: release grant %s: %w", grantID, err)
	}
	if err != nil {
		return Grant{}, 0, 0, 0, fmt.Errorf("promo: lock release grant %s: %w", grantID, err)
	}
	if grant.TenantID != tenantID || grant.UserID != userID {
		return Grant{}, 0, 0, 0, fmt.Errorf("%w: grant %s tenant/user mismatch", ErrInvalidArgument, grantID)
	}
	if grant.Status != GrantStatusIssued {
		return Grant{}, 0, 0, 0, fmt.Errorf("promo: release grant %s: grant is not issued", grantID)
	}
	if status != WageringStatusActive && status != WageringStatusCompleted {
		return Grant{}, 0, 0, 0, fmt.Errorf("promo: release grant %s: invalid wagering status %d", grantID, status)
	}
	if err := tx.Commit(ctx); err != nil {
		return Grant{}, 0, 0, 0, fmt.Errorf("promo: commit release read for grant %s: %w", grantID, err)
	}
	grant.ExpireAt = grant.ExpireAt.UTC()
	if grant.IssuedAt != nil {
		issuedAt := grant.IssuedAt.UTC()
		grant.IssuedAt = &issuedAt
	}
	return grant, required, accrued, status, nil
}

func (s *Store) markWageringReleased(ctx context.Context, grantID, journalNo string) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("promo: begin release completion for grant %s: %w", grantID, err)
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE promo_wagering
		SET status=$2,release_journal_no=$3,released_at=clock_timestamp(),updated_at=clock_timestamp()
		WHERE grant_id=$1 AND status=$4`, grantID, WageringStatusCompleted, journalNo, WageringStatusActive)
	if err != nil {
		return false, fmt.Errorf("promo: complete release for grant %s: %w", grantID, err)
	}
	if tag.RowsAffected() == 0 {
		var status int16
		if err := tx.QueryRow(ctx, `SELECT status FROM promo_wagering WHERE grant_id=$1`, grantID).Scan(&status); err != nil {
			return false, fmt.Errorf("promo: inspect concurrent release for grant %s: %w", grantID, err)
		}
		if status != WageringStatusCompleted {
			return false, fmt.Errorf("promo: complete release for grant %s: wagering status is %d", grantID, status)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("promo: commit release completion for grant %s: %w", grantID, err)
	}
	return tag.RowsAffected() == 1, nil
}

func releaseJournalNo(grantID string) string { return "promo-release:" + grantID }

// registerTurnoverEvent records the bet as delivered. It reports whether the
// bet was already delivered and refuses a replay whose payload differs, since
// that means two distinct bets collided on the same id.
func registerTurnoverEvent(ctx context.Context, tx pgx.Tx, tenantID, userID, betID string, stakeMinor int64) (bool, error) {
	tag, err := tx.Exec(ctx, `
		INSERT INTO promo_turnover_events (tenant_id,bet_id,user_id,stake_minor)
		VALUES ($1,$2,$3,$4)
		ON CONFLICT (tenant_id,bet_id) DO NOTHING`, tenantID, betID, userID, stakeMinor)
	if err != nil {
		return false, fmt.Errorf("promo: register turnover event: %w", err)
	}
	if tag.RowsAffected() == 1 {
		return false, nil
	}
	var storedUserID string
	var storedStake int64
	if err := tx.QueryRow(ctx, `
		SELECT user_id,stake_minor FROM promo_turnover_events
		WHERE tenant_id=$1 AND bet_id=$2`, tenantID, betID).Scan(&storedUserID, &storedStake); err != nil {
		return false, fmt.Errorf("promo: read delivered turnover event: %w", err)
	}
	if storedUserID != userID || storedStake != stakeMinor {
		return false, fmt.Errorf("%w: bet %s was already delivered with a different user or stake", ErrTurnoverEventConflict, betID)
	}
	return true, nil
}

func validateTurnoverArgs(lg *ledger.Store, tenantID, userID, betID string, stakeMinor int64) error {
	if tenantID == "" || userID == "" || betID == "" || lg == nil || stakeMinor < 0 {
		return fmt.Errorf("%w: tenant, user, bet and ledger are required; stake must be non-negative", ErrInvalidArgument)
	}
	return nil
}

func validateReleaseArgs(lg *ledger.Store, tenantID, userID, grantID string) error {
	if tenantID == "" || userID == "" || grantID == "" || lg == nil {
		return fmt.Errorf("%w: tenant, user, grant and ledger are required", ErrInvalidArgument)
	}
	return nil
}
