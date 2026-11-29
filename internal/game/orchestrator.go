package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/oklog/ulid/v2"
)

// ErrNoRound indicates that a table has no round in an active status.
var ErrNoRound = errors.New("game: no current round")

// Round is the latest active round for a table.
type Round struct {
	TenantID   string
	ID         string
	TableID    string
	Kind       RoundKind
	RoundNo    int64
	Status     int16
	OpenedAt   time.Time
	LockAt     time.Time
	DrawAt     *time.Time
	SettledAt  *time.Time
	ResultCode string
	ResultMeta json.RawMessage
}

// TableSchedule describes one table's round cadence.
type TableSchedule struct {
	TableID       string
	GameID        string
	RoundInterval time.Duration
	BettingWindow time.Duration
}

// Orchestrator advances all configured tables by one scheduling step.
type Orchestrator struct {
	Store     *Store
	Ledger    *ledger.Store
	Now       func() time.Time
	Draw      func(tableID, roundID string) (code string, meta map[string]string, err error)
	Evaluate  BetEvaluator
	Schedules []TableSchedule
}

// CurrentRound returns the newest active round for a tenant and table.
func (s *Store) CurrentRound(ctx context.Context, tenantID, tableID string) (Round, error) {
	var round Round
	var kind int16
	var drawAt, settledAt sql.NullTime
	var resultMeta []byte
	err := s.pool.QueryRow(ctx, `
		SELECT tenant_id, id, table_id, kind, round_no, status, opened_at, lock_at,
		       draw_at, settled_at, COALESCE(result_code, ''), COALESCE(result_meta, '{}'::jsonb)
		FROM rounds
		WHERE tenant_id = $1 AND table_id = $2 AND status BETWEEN $3 AND $4
		ORDER BY round_no DESC, created_at DESC, id DESC
		LIMIT 1`, tenantID, tableID, RoundStatusScheduled, RoundStatusSettling).Scan(
		&round.TenantID, &round.ID, &round.TableID, &kind, &round.RoundNo, &round.Status,
		&round.OpenedAt, &round.LockAt, &drawAt, &settledAt, &round.ResultCode, &resultMeta,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Round{}, ErrNoRound
	}
	if err != nil {
		return Round{}, fmt.Errorf("game: current round: %w", err)
	}
	round.Kind = RoundKind(kind)
	if drawAt.Valid {
		value := drawAt.Time
		round.DrawAt = &value
	}
	if settledAt.Valid {
		value := settledAt.Time
		round.SettledAt = &value
	}
	round.ResultMeta = json.RawMessage(resultMeta)
	return round, nil
}

// Step advances every schedule once and reports per-table failures together.
func (o *Orchestrator) Step(ctx context.Context, tenantID string) error {
	if o.Store == nil {
		return errors.New("game: orchestrator store is required")
	}
	now := time.Now()
	if o.Now != nil {
		now = o.Now()
	}
	var failures []error
	for _, schedule := range o.Schedules {
		if err := o.stepSchedule(ctx, tenantID, schedule, now); err != nil {
			failures = append(failures, fmt.Errorf("game: table %s: %w", schedule.TableID, err))
		}
	}
	return errors.Join(failures...)
}

func (o *Orchestrator) stepSchedule(ctx context.Context, tenantID string, schedule TableSchedule, now time.Time) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("panic: %v", recovered)
		}
	}()
	if schedule.TableID == "" || schedule.GameID == "" {
		return errors.New("table_id and game_id are required")
	}
	if schedule.RoundInterval <= 0 || schedule.BettingWindow <= 0 || schedule.BettingWindow >= schedule.RoundInterval {
		return errors.New("round_interval must be positive and betting_window must be between zero and round_interval")
	}
	table, err := o.Store.GetTable(ctx, tenantID, schedule.TableID)
	if err != nil {
		return err
	}
	if table.GameID != schedule.GameID {
		return fmt.Errorf("table game %q does not match schedule game %q", table.GameID, schedule.GameID)
	}
	if table.Status != TableStatusOpen {
		return nil
	}

	round, err := o.Store.CurrentRound(ctx, tenantID, schedule.TableID)
	switch {
	case err == nil:
		return o.advanceRound(ctx, tenantID, round, schedule, now)
	case errors.Is(err, ErrNoRound):
		return o.createRound(ctx, tenantID, schedule, now)
	default:
		return err
	}
}

func (o *Orchestrator) advanceRound(ctx context.Context, tenantID string, round Round, schedule TableSchedule, now time.Time) error {
	switch round.Status {
	case RoundStatusScheduled:
		if err := o.openRound(ctx, tenantID, round.ID); err != nil {
			return err
		}
		slog.Info("game round opened", "tenant_id", tenantID, "table_id", round.TableID, "round_id", round.ID, "status", RoundStatusOpen)
		return nil
	case RoundStatusOpen:
		if now.Before(round.LockAt) {
			return nil
		}
		if err := o.Store.LockRound(ctx, tenantID, round.ID); err != nil && !o.roundReached(ctx, tenantID, round.ID, RoundStatusLocked) {
			return err
		}
		slog.Info("game round locked", "tenant_id", tenantID, "table_id", round.TableID, "round_id", round.ID, "status", RoundStatusLocked)
		return nil
	case RoundStatusLocked:
		if round.DrawAt == nil {
			drawAt := round.LockAt.Add(schedule.RoundInterval - schedule.BettingWindow)
			if err := o.Store.backfillRoundDrawAt(ctx, tenantID, round.ID, RoundStatusLocked, drawAt); err != nil {
				return err
			}
			round.DrawAt = &drawAt
		}
		if now.Before(*round.DrawAt) {
			return nil
		}
		if o.Draw == nil {
			return errors.New("draw function is required")
		}
		code, meta, err := o.Draw(round.TableID, round.ID)
		if err != nil {
			return fmt.Errorf("draw: %w", err)
		}
		if err := o.Store.DrawRound(ctx, tenantID, round.ID, code, meta); err != nil && !o.roundReached(ctx, tenantID, round.ID, RoundStatusDrawing) {
			return err
		}
		slog.Info("game round drawn", "tenant_id", tenantID, "table_id", round.TableID, "round_id", round.ID, "status", RoundStatusDrawing, "result_code", code)
		return nil
	case RoundStatusDrawing:
		if round.DrawAt == nil {
			return errors.New("drawing round has no draw_at")
		}
		if now.Before(round.DrawAt.Add(5 * time.Second)) {
			return nil
		}
		return o.settleRound(ctx, tenantID, round)
	case RoundStatusSettling:
		return o.settleRound(ctx, tenantID, round)
	default:
		return fmt.Errorf("%w: unexpected active status %d", ErrInvalidRoundTransition, round.Status)
	}
}

func (o *Orchestrator) settleRound(ctx context.Context, tenantID string, round Round) error {
	if o.Ledger == nil {
		return errors.New("ledger store is required")
	}
	var stats RoundSettleStats
	var err error
	if o.Evaluate == nil {
		stats, err = o.Store.SettleRound(ctx, o.Ledger, tenantID, round.ID)
	} else {
		stats, err = o.Store.SettleRoundWithEvaluator(ctx, o.Ledger, tenantID, round.ID, o.Evaluate)
	}
	if err != nil {
		return err
	}
	slog.Info("game round settled", "tenant_id", tenantID, "table_id", round.TableID, "round_id", round.ID, "status", RoundStatusSettled, "settled_bets", stats.Settled)
	return nil
}

func (o *Orchestrator) createRound(ctx context.Context, tenantID string, schedule TableSchedule, now time.Time) error {
	conn, err := o.Store.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("game: create round: acquire table lock: %w", err)
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("game: create round: begin table lock: %w", err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, fmt.Sprintf("%d:%s:%s", len(tenantID), tenantID, schedule.TableID)); err != nil {
		return fmt.Errorf("game: create round: lock table: %w", err)
	}

	// Another orchestrator may have created the round while this caller waited.
	round, err := o.Store.CurrentRound(ctx, tenantID, schedule.TableID)
	if err == nil {
		if err := o.openRound(ctx, tenantID, round.ID); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if !errors.Is(err, ErrNoRound) {
		return err
	}
	lastEndedAt, found, err := o.Store.lastRoundEndedAt(ctx, tenantID, schedule.TableID)
	if err != nil {
		return err
	}
	if found && now.Before(lastEndedAt.Add(schedule.RoundInterval)) {
		return tx.Commit(ctx)
	}
	roundNo, err := strconv.ParseInt(now.UTC().Format("20060102150405"), 10, 64)
	if err != nil {
		return fmt.Errorf("round_no: %w", err)
	}
	lockAt := now.Add(schedule.BettingWindow)
	drawAt := lockAt.Add(schedule.RoundInterval - schedule.BettingWindow)
	roundID := ulid.Make().String()
	if err := o.Store.CreateRound(ctx, RoundSpec{
		ID:            roundID,
		TenantID:      tenantID,
		TableID:       schedule.TableID,
		Kind:          RoundKindInstant,
		RoundNo:       roundNo,
		OpenedAt:      now,
		LockAt:        lockAt,
		DrawAt:        drawAt,
		PluginVersion: "v1",
	}); err != nil {
		if !isUniqueViolation(err) {
			return err
		}
		current, currentErr := o.Store.CurrentRound(ctx, tenantID, schedule.TableID)
		if currentErr != nil {
			return err
		}
		if err := o.openRound(ctx, tenantID, current.ID); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("game: create round: release table lock: %w", err)
		}
		slog.Info("game round created", "tenant_id", tenantID, "table_id", schedule.TableID, "round_id", current.ID, "round_no", current.RoundNo, "status", RoundStatusOpen)
		return nil
	}
	if err := o.openRound(ctx, tenantID, roundID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("game: create round: release table lock: %w", err)
	}
	slog.Info("game round created", "tenant_id", tenantID, "table_id", schedule.TableID, "round_id", roundID, "round_no", roundNo, "status", RoundStatusOpen)
	return nil
}

func (o *Orchestrator) openRound(ctx context.Context, tenantID, roundID string) error {
	if err := o.Store.OpenRound(ctx, tenantID, roundID); err != nil && !o.roundReached(ctx, tenantID, roundID, RoundStatusOpen) {
		return err
	}
	return nil
}

func (o *Orchestrator) roundReached(ctx context.Context, tenantID, roundID string, status int16) bool {
	current, err := o.Store.getRoundStatus(ctx, tenantID, roundID)
	return err == nil && current >= status && current <= RoundStatusSettled
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func (s *Store) backfillRoundDrawAt(ctx context.Context, tenantID, roundID string, status int16, drawAt time.Time) error {
	if _, err := s.pool.Exec(ctx, `
		UPDATE rounds SET draw_at = $3
		WHERE id = $1 AND tenant_id = $2 AND status = $4 AND draw_at IS NULL`,
		roundID, tenantID, drawAt, status); err != nil {
		return fmt.Errorf("game: backfill round draw_at: %w", err)
	}
	return nil
}

func (s *Store) lastRoundEndedAt(ctx context.Context, tenantID, tableID string) (time.Time, bool, error) {
	var endedAt time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(ended_at, settled_at, created_at)
		FROM rounds
		WHERE tenant_id = $1 AND table_id = $2 AND status IN ($3, $4, $5)
		ORDER BY COALESCE(ended_at, settled_at, created_at) DESC
		LIMIT 1`, tenantID, tableID, RoundStatusSettled, RoundStatusCancelled, RoundStatusVoided).Scan(&endedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("game: last round ended_at: %w", err)
	}
	return endedAt, true, nil
}
