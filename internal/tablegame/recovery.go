package tablegame

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
)

// RecoverInterruptedRounds reconciles the crash window between committing a
// draw and opening its table round. A valid round still inside both betting
// deadlines is opened without touching its commitment or result. Expired or
// mismatched rounds are voided through the normal idempotent refund path, and
// their draw is voided only after the round is durably voided. Voided rounds are
// included so a crash between those two writes is also retried safely.
func (s *Store) RecoverInterruptedRounds(ctx context.Context, lg *ledger.Store, limit int) (int, error) {
	if lg == nil {
		return 0, errors.New("tablegame: ledger is required for round recovery")
	}
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT r.id, r.tenant_id
		FROM table_rounds r
		JOIN draws d ON d.id = r.id AND d.tenant_id = r.tenant_id
		WHERE d.status = 'betting_open' AND r.status IN ('scheduled', 'voided')
		ORDER BY r.lock_at, r.id
		LIMIT $1`, limit)
	if err != nil {
		return 0, fmt.Errorf("tablegame: scan interrupted rounds: %w", err)
	}
	type candidate struct{ id, tenantID string }
	var candidates []candidate
	for rows.Next() {
		var item candidate
		if err := rows.Scan(&item.id, &item.tenantID); err != nil {
			rows.Close()
			return 0, fmt.Errorf("tablegame: scan interrupted round: %w", err)
		}
		candidates = append(candidates, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("tablegame: iterate interrupted rounds: %w", err)
	}
	rows.Close()

	recovered := 0
	var errs []error
	for _, item := range candidates {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		changed, err := s.recoverInterruptedRound(ctx, lg, item.tenantID, item.id)
		if err != nil {
			errs = append(errs, fmt.Errorf("tablegame: recover round %s: %w", item.id, err))
			continue
		}
		if changed {
			recovered++
		}
	}
	return recovered, errors.Join(errs...)
}

func (s *Store) recoverInterruptedRound(ctx context.Context, lg *ledger.Store, tenantID, roundID string) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	var status RoundStatus
	var tableID, gameID string
	var roundNo int64
	var openedAt, lockAt time.Time
	var drawAt sql.NullTime
	if err := tx.QueryRow(ctx, `
		SELECT table_id, game_id, round_no, status, opened_at, lock_at, draw_at
		FROM table_rounds WHERE id = $1 AND tenant_id = $2 FOR UPDATE`, roundID, tenantID).
		Scan(&tableID, &gameID, &roundNo, &status, &openedAt, &lockAt, &drawAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, tx.Commit(ctx)
		}
		return false, err
	}
	if status != StatusScheduled && status != StatusVoided {
		return false, tx.Commit(ctx)
	}

	var drawStatus, drawTableID, drawGameID string
	var drawRoundNo int64
	var bettingOpensAt, bettingClosesAt, drawDrawAt time.Time
	if err := tx.QueryRow(ctx, `
		SELECT status, table_id, game_id, round_no, betting_opens_at, betting_closes_at, draw_at
		FROM draws WHERE id = $1 AND tenant_id = $2 FOR UPDATE`, roundID, tenantID).
		Scan(&drawStatus, &drawTableID, &drawGameID, &drawRoundNo, &bettingOpensAt, &bettingClosesAt, &drawDrawAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, tx.Commit(ctx)
		}
		return false, err
	}
	if drawStatus != "betting_open" {
		return false, tx.Commit(ctx)
	}

	now := time.Now().UTC()
	matches := drawTableID == tableID && drawGameID == gameID && drawRoundNo == roundNo &&
		openedAt.Equal(bettingOpensAt) && lockAt.Equal(bettingClosesAt) &&
		(!drawAt.Valid || drawAt.Time.Equal(drawDrawAt))
	canOpen := status == StatusScheduled && matches && now.After(bettingOpensAt) &&
		now.Before(lockAt) && now.Before(bettingClosesAt)
	if canOpen {
		tag, err := tx.Exec(ctx, `
			UPDATE table_rounds SET status = 'open'
			WHERE id = $1 AND tenant_id = $2 AND status = 'scheduled'`, roundID, tenantID)
		if err != nil {
			return false, err
		}
		if tag.RowsAffected() == 0 {
			return false, tx.Commit(ctx)
		}
		return true, tx.Commit(ctx)
	}
	if err := tx.Rollback(ctx); err != nil {
		return false, err
	}

	if status == StatusScheduled {
		if _, err := s.VoidRound(ctx, lg, tenantID, roundID); err != nil {
			return false, err
		}
	}
	return s.voidRecoveredDraw(ctx, tenantID, roundID)
}

func (s *Store) voidRecoveredDraw(ctx context.Context, tenantID, roundID string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE draws d
		SET status = 'voided', voided_at = now(), void_reason = 'table round recovery: expired or mismatched draw',
		    updated_at = now()
		WHERE d.id = $1 AND d.tenant_id = $2 AND d.status = 'betting_open'
		  AND EXISTS (SELECT 1 FROM table_rounds r
		              WHERE r.id = d.id AND r.tenant_id = d.tenant_id AND r.status = 'voided')`,
		roundID, tenantID)
	if err != nil {
		return false, fmt.Errorf("void recovered draw: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return true, nil
	}
	// Another recoverer may have finished the same compensation. It is a
	// successful no-op only if the draw is already voided; otherwise the
	// candidate changed concurrently and no longer needs recovery.
	var status string
	if err := s.pool.QueryRow(ctx, `SELECT status FROM draws WHERE id = $1 AND tenant_id = $2`, roundID, tenantID).Scan(&status); err != nil {
		return false, err
	}
	if status != "voided" {
		return false, errors.New("draw changed during recovery")
	}
	return false, nil
}
