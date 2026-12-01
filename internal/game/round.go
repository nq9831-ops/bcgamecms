package game

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
)

var (
	// ErrRoundNotFound indicates that the round does not exist in the tenant.
	ErrRoundNotFound = errors.New("game: round not found")
	// ErrInvalidRoundTransition indicates that a round status change is not allowed.
	ErrInvalidRoundTransition = errors.New("game: invalid round transition")
)

// RoundSpec describes a scheduled instant, hand, or tick round.
type RoundSpec struct {
	ID            string
	TenantID      string
	TableID       string
	Kind          RoundKind
	RoundNo       int64
	OpenedAt      time.Time
	LockAt        time.Time
	DrawAt        time.Time
	PluginVersion string
}

// RoundSettleStats summarizes one SettleRound attempt.
type RoundSettleStats struct {
	Scanned int
	Settled int
	Errors  int
}

// RoundRefundStats summarizes one cancellation or void attempt.
type RoundRefundStats struct {
	Scanned  int
	Refunded int
	Errors   int
}

// CreateRound inserts a round in scheduled status.
func (s *Store) CreateRound(ctx context.Context, spec RoundSpec) error {
	if spec.ID == "" || spec.TenantID == "" || spec.TableID == "" {
		return errors.New("game: create round: id, tenant_id and table_id are required")
	}
	if spec.Kind != RoundKindInstant && spec.Kind != RoundKindHand && spec.Kind != RoundKindTick {
		return fmt.Errorf("game: create round: unknown kind %d", spec.Kind)
	}
	if spec.RoundNo <= 0 {
		return errors.New("game: create round: round_no must be positive")
	}
	if spec.OpenedAt.IsZero() || spec.LockAt.IsZero() || spec.LockAt.Before(spec.OpenedAt) {
		return errors.New("game: create round: lock_at must not precede opened_at")
	}
	if !spec.DrawAt.IsZero() && spec.DrawAt.Before(spec.LockAt) {
		return errors.New("game: create round: draw_at must not precede lock_at")
	}
	if spec.PluginVersion == "" {
		spec.PluginVersion = "v1"
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("game: create round: begin: %w", err)
	}
	defer tx.Rollback(ctx)

	var tableStatus int16
	if err := tx.QueryRow(ctx, `SELECT status FROM game_tables WHERE id = $1 AND tenant_id = $2 FOR UPDATE`, spec.TableID, spec.TenantID).Scan(&tableStatus); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTableNotFound
		}
		return fmt.Errorf("game: create round: table: %w", err)
	}
	if tableStatus != TableStatusOpen {
		return errors.New("game: create round: table not open")
	}

	var drawAt any
	if !spec.DrawAt.IsZero() {
		drawAt = spec.DrawAt
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO rounds (id, tenant_id, table_id, kind, round_no, status, opened_at, lock_at, draw_at, plugin_version)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		spec.ID, spec.TenantID, spec.TableID, spec.Kind, spec.RoundNo, RoundStatusScheduled, spec.OpenedAt, spec.LockAt, drawAt, spec.PluginVersion); err != nil {
		return fmt.Errorf("game: create round: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("game: create round: commit: %w", err)
	}
	return nil
}

// OpenRound moves a scheduled round to open.
func (s *Store) OpenRound(ctx context.Context, tenantID, roundID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("game: open round: begin: %w", err)
	}
	defer tx.Rollback(ctx)

	var tableID string
	if err := tx.QueryRow(ctx, `SELECT table_id FROM rounds WHERE id = $1 AND tenant_id = $2`, roundID, tenantID).Scan(&tableID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRoundNotFound
		}
		return fmt.Errorf("game: open round: load table: %w", err)
	}
	var tableStatus int16
	if err := tx.QueryRow(ctx, `SELECT status FROM game_tables WHERE id = $1 AND tenant_id = $2 FOR UPDATE`, tableID, tenantID).Scan(&tableStatus); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTableNotFound
		}
		return fmt.Errorf("game: open round: lock table: %w", err)
	}
	if tableStatus != TableStatusOpen {
		return errors.New("game: open round: table not open")
	}
	tag, err := tx.Exec(ctx, `UPDATE rounds SET status = $3 WHERE id = $1 AND tenant_id = $2 AND status = $4`, roundID, tenantID, RoundStatusOpen, RoundStatusScheduled)
	if err != nil {
		return fmt.Errorf("game: open round: %w", err)
	}
	if tag.RowsAffected() == 0 {
		var current int16
		if err := tx.QueryRow(ctx, `SELECT status FROM rounds WHERE id = $1 AND tenant_id = $2`, roundID, tenantID).Scan(&current); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrRoundNotFound
			}
			return fmt.Errorf("game: open round: reread status: %w", err)
		}
		return s.invalidTransition(current, RoundStatusOpen)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("game: open round: commit: %w", err)
	}
	return nil
}

// LockRound moves an open round to locked and rejects subsequent new bets.
func (s *Store) LockRound(ctx context.Context, tenantID, roundID string) error {
	return s.transitionRound(ctx, tenantID, roundID, RoundStatusOpen, RoundStatusLocked)
}

// DrawRound moves a locked round to drawing and records the authoritative result.
func (s *Store) DrawRound(ctx context.Context, tenantID, roundID, resultCode string, resultMeta map[string]string) error {
	if resultCode == "" {
		return errors.New("game: draw round: result_code is required")
	}
	var gameID string
	if err := s.pool.QueryRow(ctx, `
		SELECT gt.game_id
		FROM rounds r
		JOIN game_tables gt ON gt.id = r.table_id AND gt.tenant_id = r.tenant_id
		WHERE r.id = $1 AND r.tenant_id = $2`, roundID, tenantID).Scan(&gameID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRoundNotFound
		}
		return fmt.Errorf("game: draw round: load game: %w", err)
	}
	if isDiceGame(gameID) {
		if err := validateDiceResult(resultCode); err != nil {
			return err
		}
	}
	var meta any
	if len(resultMeta) > 0 {
		encoded, err := json.Marshal(resultMeta)
		if err != nil {
			return fmt.Errorf("game: draw round: encode result_meta: %w", err)
		}
		meta = string(encoded)
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE rounds SET status = $3, draw_at = COALESCE(draw_at, now()), result_code = $4, result_meta = $5
		WHERE id = $1 AND tenant_id = $2 AND status = $6`,
		roundID, tenantID, RoundStatusDrawing, resultCode, meta, RoundStatusLocked)
	if err != nil {
		return fmt.Errorf("game: draw round: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return s.transitionError(ctx, tenantID, roundID, RoundStatusDrawing)
	}
	return nil
}

// BetEvaluator evaluates one accepted bet for a game plugin.
type BetEvaluator func(gameID, selection, resultCode string, stake int64) (bool, int64, error)

// SettleRound moves a drawing round through settling to settled. Each accepted
// bet is evaluated and passed to SettleBet; a failed bet does not block others.
func (s *Store) SettleRound(ctx context.Context, lg *ledger.Store, tenantID, roundID string) (RoundSettleStats, error) {
	return s.SettleRoundWithEvaluator(ctx, lg, tenantID, roundID, evaluateRoundBet)
}

// SettleRoundWithEvaluator uses the supplied game-plugin evaluator instead of
// the built-in dice evaluator.
func (s *Store) SettleRoundWithEvaluator(ctx context.Context, lg *ledger.Store, tenantID, roundID string, evaluate BetEvaluator) (RoundSettleStats, error) {
	var stats RoundSettleStats
	if evaluate == nil {
		return stats, errors.New("game: bet evaluator is required")
	}
	status, err := s.getRoundStatus(ctx, tenantID, roundID)
	if err != nil {
		return stats, err
	}
	switch status {
	case RoundStatusSettled:
		return stats, nil
	case RoundStatusDrawing:
		if err := s.transitionRoundIdempotent(ctx, tenantID, roundID, RoundStatusDrawing, RoundStatusSettling); err != nil {
			status, statusErr := s.getRoundStatus(ctx, tenantID, roundID)
			if statusErr != nil {
				return stats, statusErr
			}
			if status == RoundStatusSettled {
				return stats, nil
			}
			if status != RoundStatusSettling {
				return stats, err
			}
		}
	case RoundStatusSettling:
	default:
		return stats, s.invalidTransition(status, RoundStatusSettling)
	}

	var resultCode string
	if err := s.pool.QueryRow(ctx, `SELECT result_code FROM rounds WHERE id = $1 AND tenant_id = $2`, roundID, tenantID).Scan(&resultCode); err != nil {
		return stats, fmt.Errorf("game: settle round: load result: %w", err)
	}

	rows, err := s.pool.Query(ctx, `
		SELECT b.id, b.game_id, bi.selection, bi.stake_minor
		FROM bets b
		JOIN bet_items bi ON bi.bet_id = b.id AND bi.item_no = 1
		WHERE b.tenant_id = $1 AND b.round_id = $2 AND b.status = $3
		ORDER BY b.id`, tenantID, roundID, BetStatusAccepted)
	if err != nil {
		return stats, fmt.Errorf("game: settle round: scan bets: %w", err)
	}
	type pendingBet struct {
		id        string
		gameID    string
		selection string
		stake     int64
	}
	var pending []pendingBet
	for rows.Next() {
		var bet pendingBet
		if err := rows.Scan(&bet.id, &bet.gameID, &bet.selection, &bet.stake); err != nil {
			rows.Close()
			return stats, fmt.Errorf("game: settle round: scan bet: %w", err)
		}
		pending = append(pending, bet)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return stats, fmt.Errorf("game: settle round: iterate bets: %w", err)
	}
	rows.Close()

	stats.Scanned = len(pending)
	var failures []error
	for _, bet := range pending {
		win, payout, err := evaluate(bet.gameID, bet.selection, resultCode, bet.stake)
		if err == nil {
			err = s.SettleBet(ctx, lg, tenantID, bet.id, win, payout)
		}
		if err != nil {
			stats.Errors++
			failures = append(failures, fmt.Errorf("bet %s: %w", bet.id, err))
			continue
		}
		stats.Settled++
	}

	var remaining int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM bets WHERE tenant_id = $1 AND round_id = $2 AND status = $3`, tenantID, roundID, BetStatusAccepted).Scan(&remaining); err != nil {
		return stats, fmt.Errorf("game: settle round: count remaining: %w", err)
	}
	if remaining > 0 {
		return stats, fmt.Errorf("game: settle round: %d bets unfinished: %w", remaining, errors.Join(failures...))
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE rounds SET status = $3, settled_at = now(), ended_at = now()
		WHERE id = $1 AND tenant_id = $2 AND status = $4`,
		roundID, tenantID, RoundStatusSettled, RoundStatusSettling)
	if err != nil {
		return stats, fmt.Errorf("game: settle round: mark settled: %w", err)
	}
	if tag.RowsAffected() == 0 {
		status, err := s.getRoundStatus(ctx, tenantID, roundID)
		if err != nil {
			return stats, err
		}
		if status == RoundStatusSettled {
			return stats, nil
		}
		return stats, s.transitionError(ctx, tenantID, roundID, RoundStatusSettled)
	}
	return stats, nil
}

// CancelRound moves a scheduled, open, or locked round to cancelled and
// refunds every accepted bet. Repeated calls resume interrupted refunds.
func (s *Store) CancelRound(ctx context.Context, lg *ledger.Store, tenantID, roundID string) (RoundRefundStats, error) {
	var stats RoundRefundStats
	status, err := s.getRoundStatus(ctx, tenantID, roundID)
	if err != nil {
		return stats, err
	}
	if status != RoundStatusCancelled {
		if status != RoundStatusScheduled && status != RoundStatusOpen && status != RoundStatusLocked {
			return stats, s.invalidTransition(status, RoundStatusCancelled)
		}
		tag, err := s.pool.Exec(ctx, `
			UPDATE rounds
			SET status = $3, settled_at = COALESCE(settled_at, now()), ended_at = COALESCE(ended_at, now())
			WHERE id = $1 AND tenant_id = $2 AND status = $4`,
			roundID, tenantID, RoundStatusCancelled, status)
		if err != nil {
			return stats, fmt.Errorf("game: cancel round: transition: %w", err)
		}
		if tag.RowsAffected() == 0 {
			current, err := s.getRoundStatus(ctx, tenantID, roundID)
			if err != nil {
				return stats, err
			}
			if current != RoundStatusCancelled {
				return stats, s.invalidTransition(current, RoundStatusCancelled)
			}
		}
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE rounds SET settled_at = COALESCE(settled_at, now()), ended_at = COALESCE(ended_at, now())
		WHERE id = $1 AND tenant_id = $2 AND status = $3 AND (settled_at IS NULL OR ended_at IS NULL)`,
		roundID, tenantID, RoundStatusCancelled); err != nil {
		return stats, fmt.Errorf("game: cancel round: record ended_at: %w", err)
	}
	return s.refundRoundBets(ctx, lg, tenantID, roundID, "refund")
}

// VoidRound reverses each settled bet before moving the round to voided. A
// failed reversal leaves the round settled so a later call can retry it.
func (s *Store) VoidRound(ctx context.Context, lg *ledger.Store, tenantID, roundID string) (RoundRefundStats, error) {
	var stats RoundRefundStats
	status, err := s.getRoundStatus(ctx, tenantID, roundID)
	if err != nil {
		return stats, err
	}
	if status == RoundStatusVoided {
		return stats, nil
	}
	if status != RoundStatusSettled {
		return stats, s.invalidTransition(status, RoundStatusVoided)
	}

	rows, err := s.pool.Query(ctx, `
		SELECT id, user_id, currency, total_stake_minor, total_payout_minor
		FROM bets
		WHERE tenant_id = $1 AND round_id = $2 AND status = $3
		ORDER BY id`, tenantID, roundID, BetStatusSettled)
	if err != nil {
		return stats, fmt.Errorf("game: void round: scan bets: %w", err)
	}
	type settledBet struct {
		id       string
		userID   string
		currency string
		stake    int64
		payout   int64
	}
	var pending []settledBet
	for rows.Next() {
		var bet settledBet
		if err := rows.Scan(&bet.id, &bet.userID, &bet.currency, &bet.stake, &bet.payout); err != nil {
			rows.Close()
			return stats, fmt.Errorf("game: void round: scan bet: %w", err)
		}
		pending = append(pending, bet)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return stats, fmt.Errorf("game: void round: iterate bets: %w", err)
	}
	rows.Close()

	stats.Scanned = len(pending)
	var failures []error
	for _, bet := range pending {
		changed, err := s.reverseSettledBet(ctx, lg, tenantID, bet.id, bet.userID, bet.currency, bet.stake, bet.payout)
		if err != nil {
			stats.Errors++
			failures = append(failures, fmt.Errorf("bet %s: %w", bet.id, err))
			continue
		}
		if changed {
			stats.Refunded++
		}
	}
	if err := errors.Join(failures...); err != nil {
		return stats, err
	}
	var remaining int
	if err := s.pool.QueryRow(ctx, `
		SELECT count(*) FROM bets
		WHERE tenant_id = $1 AND round_id = $2 AND status = $3`,
		tenantID, roundID, BetStatusSettled).Scan(&remaining); err != nil {
		return stats, fmt.Errorf("game: void round: count remaining: %w", err)
	}
	if remaining > 0 {
		return stats, fmt.Errorf("game: void round: %d bets unfinished", remaining)
	}
	if err := s.transitionRoundIdempotent(ctx, tenantID, roundID, RoundStatusSettled, RoundStatusVoided); err != nil {
		return stats, err
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE rounds SET ended_at = COALESCE(ended_at, now())
		WHERE id = $1 AND tenant_id = $2 AND status = $3`,
		roundID, tenantID, RoundStatusVoided); err != nil {
		return stats, fmt.Errorf("game: void round: record ended_at: %w", err)
	}
	return stats, nil
}

func (s *Store) refundRoundBets(ctx context.Context, lg *ledger.Store, tenantID, roundID, journalPrefix string) (RoundRefundStats, error) {
	var stats RoundRefundStats
	rows, err := s.pool.Query(ctx, `
		SELECT id, user_id, currency, total_stake_minor
		FROM bets
		WHERE tenant_id = $1 AND round_id = $2 AND status = $3
		ORDER BY id`, tenantID, roundID, BetStatusAccepted)
	if err != nil {
		return stats, fmt.Errorf("game: refund round: scan bets: %w", err)
	}
	type acceptedBet struct {
		id       string
		userID   string
		currency string
		stake    int64
	}
	var pending []acceptedBet
	for rows.Next() {
		var bet acceptedBet
		if err := rows.Scan(&bet.id, &bet.userID, &bet.currency, &bet.stake); err != nil {
			rows.Close()
			return stats, fmt.Errorf("game: refund round: scan bet: %w", err)
		}
		pending = append(pending, bet)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return stats, fmt.Errorf("game: refund round: iterate bets: %w", err)
	}
	rows.Close()

	stats.Scanned = len(pending)
	var failures []error
	for _, bet := range pending {
		changed, err := s.refundBet(ctx, lg, tenantID, bet.id, bet.userID, bet.currency, bet.stake, journalPrefix)
		if err != nil {
			stats.Errors++
			failures = append(failures, fmt.Errorf("bet %s: %w", bet.id, err))
			continue
		}
		if changed {
			stats.Refunded++
		}
	}
	return stats, errors.Join(failures...)
}

func (s *Store) refundBet(ctx context.Context, lg *ledger.Store, tenantID, betID, userID, currency string, stake int64, journalPrefix string) (bool, error) {
	var status int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM bets WHERE id = $1 AND tenant_id = $2`, betID, tenantID).Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, errors.New("game: refund: bet not found")
		}
		return false, fmt.Errorf("game: refund: load bet: %w", err)
	}
	if status == BetStatusCancelled {
		return false, nil
	}
	if status != BetStatusAccepted {
		return false, fmt.Errorf("game: refund: bet status %d is not accepted", status)
	}

	journalNo := journalPrefix + ":" + betID
	posted, err := lg.JournalExists(ctx, journalNo)
	if err != nil {
		return false, err
	}
	if !posted {
		walletID, err := lg.CreateAccount(ctx, tenantID, userID, currency)
		if err != nil {
			return false, fmt.Errorf("game: refund: wallet: %w", err)
		}
		if _, err := lg.Post(ctx, ledger.PostParams{
			TenantID:     tenantID,
			JournalNo:    journalNo,
			BizType:      "refund",
			BizRef:       betID,
			Currency:     currency,
			OperatorType: 1,
			OperatorID:   "system",
			Entries: []ledger.Entry{
				{AccountID: walletID, Bucket: 2, Direction: "D", Amount: stake},
				{AccountID: walletID, Bucket: 1, Direction: "C", Amount: stake},
			},
		}); err != nil {
			return false, fmt.Errorf("game: refund: ledger: %w", err)
		}
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("game: refund: begin: %w", err)
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE bets SET status = $3, settled_at = now()
		WHERE id = $1 AND tenant_id = $2 AND status = $4`, betID, tenantID, BetStatusCancelled, BetStatusAccepted)
	if err != nil {
		return false, fmt.Errorf("game: refund: mark bet: %w", err)
	}
	if tag.RowsAffected() == 0 {
		var current int16
		if err := tx.QueryRow(ctx, `SELECT status FROM bets WHERE id = $1 AND tenant_id = $2`, betID, tenantID).Scan(&current); err != nil {
			return false, fmt.Errorf("game: refund: reread bet: %w", err)
		}
		if current != BetStatusCancelled {
			return false, fmt.Errorf("game: refund: bet status changed to %d", current)
		}
		if err := tx.Commit(ctx); err != nil {
			return false, fmt.Errorf("game: refund: commit: %w", err)
		}
		return false, nil
	}
	if _, err := tx.Exec(ctx, `UPDATE bet_items SET status = 5 WHERE bet_id = $1 AND status = 1`, betID); err != nil {
		return false, fmt.Errorf("game: refund: mark items: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("game: refund: commit: %w", err)
	}
	return true, nil
}

func (s *Store) reverseSettledBet(ctx context.Context, lg *ledger.Store, tenantID, betID, userID, currency string, stake, payout int64) (bool, error) {
	var status int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM bets WHERE id = $1 AND tenant_id = $2`, betID, tenantID).Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, errors.New("game: void: bet not found")
		}
		return false, fmt.Errorf("game: void: load bet: %w", err)
	}
	if status == BetStatusReversed {
		return false, nil
	}
	if status != BetStatusSettled {
		return false, fmt.Errorf("game: void: bet status %d is not settled", status)
	}
	if payout < 0 || payout < stake && payout != 0 {
		return false, fmt.Errorf("game: void: invalid payout %d for stake %d", payout, stake)
	}

	journalNo := "void:" + betID
	posted, err := lg.JournalExists(ctx, journalNo)
	if err != nil {
		return false, err
	}
	if !posted {
		var entries []ledger.Entry
		if payout > stake {
			walletID, err := lg.CreateAccount(ctx, tenantID, userID, currency)
			if err != nil {
				return false, fmt.Errorf("game: void: wallet: %w", err)
			}
			revenueID, err := lg.EnsurePlatformAccount(ctx, tenantID, "PLATFORM_REVENUE", currency)
			if err != nil {
				return false, fmt.Errorf("game: void: revenue account: %w", err)
			}
			profit := payout - stake
			entries = []ledger.Entry{
				{AccountID: walletID, Bucket: 1, Direction: "D", Amount: profit},
				{AccountID: revenueID, Bucket: 1, Direction: "C", Amount: profit},
			}
		} else if payout == 0 {
			walletID, err := lg.CreateAccount(ctx, tenantID, userID, currency)
			if err != nil {
				return false, fmt.Errorf("game: void: wallet: %w", err)
			}
			revenueID, err := lg.EnsurePlatformAccount(ctx, tenantID, "PLATFORM_REVENUE", currency)
			if err != nil {
				return false, fmt.Errorf("game: void: revenue account: %w", err)
			}
			entries = []ledger.Entry{
				{AccountID: revenueID, Bucket: 1, Direction: "D", Amount: stake},
				{AccountID: walletID, Bucket: 1, Direction: "C", Amount: stake},
			}
		}
		if len(entries) > 0 {
			if _, err := lg.Post(ctx, ledger.PostParams{
				TenantID:     tenantID,
				JournalNo:    journalNo,
				BizType:      "void",
				BizRef:       betID,
				Currency:     currency,
				OperatorType: 1,
				OperatorID:   "system",
				Entries:      entries,
			}); err != nil {
				return false, fmt.Errorf("game: void: ledger: %w", err)
			}
		}
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("game: void: begin: %w", err)
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE bets SET status = $3
		WHERE id = $1 AND tenant_id = $2 AND status = $4`, betID, tenantID, BetStatusReversed, BetStatusSettled)
	if err != nil {
		return false, fmt.Errorf("game: void: mark bet: %w", err)
	}
	if tag.RowsAffected() == 0 {
		var current int16
		if err := tx.QueryRow(ctx, `SELECT status FROM bets WHERE id = $1 AND tenant_id = $2`, betID, tenantID).Scan(&current); err != nil {
			return false, fmt.Errorf("game: void: reread bet: %w", err)
		}
		if current != BetStatusReversed {
			return false, fmt.Errorf("game: void: bet status changed to %d", current)
		}
		if err := tx.Commit(ctx); err != nil {
			return false, fmt.Errorf("game: void: commit: %w", err)
		}
		return false, nil
	}
	if _, err := tx.Exec(ctx, `UPDATE bet_items SET status = 5 WHERE bet_id = $1 AND status IN (2,3,4)`, betID); err != nil {
		return false, fmt.Errorf("game: void: mark items: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("game: void: commit: %w", err)
	}
	return true, nil
}

func (s *Store) transitionRound(ctx context.Context, tenantID, roundID string, from, to int16) error {
	tag, err := s.pool.Exec(ctx, `UPDATE rounds SET status = $3 WHERE id = $1 AND tenant_id = $2 AND status = $4`, roundID, tenantID, to, from)
	if err != nil {
		return fmt.Errorf("game: transition round: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return s.transitionError(ctx, tenantID, roundID, to)
	}
	return nil
}

func (s *Store) transitionRoundIdempotent(ctx context.Context, tenantID, roundID string, from, to int16) error {
	tag, err := s.pool.Exec(ctx, `UPDATE rounds SET status = $3 WHERE id = $1 AND tenant_id = $2 AND status = $4`, roundID, tenantID, to, from)
	if err != nil {
		return fmt.Errorf("game: transition round: %w", err)
	}
	if tag.RowsAffected() == 0 {
		status, err := s.getRoundStatus(ctx, tenantID, roundID)
		if err != nil {
			return err
		}
		if status == to {
			return nil
		}
		return s.transitionError(ctx, tenantID, roundID, to)
	}
	return nil
}

func (s *Store) transitionError(ctx context.Context, tenantID, roundID string, to int16) error {
	status, err := s.getRoundStatus(ctx, tenantID, roundID)
	if err != nil {
		return err
	}
	return s.invalidTransition(status, to)
}

func (s *Store) invalidTransition(from, to int16) error {
	return fmt.Errorf("%w: %d -> %d", ErrInvalidRoundTransition, from, to)
}

func (s *Store) getRoundStatus(ctx context.Context, tenantID, roundID string) (int16, error) {
	var status int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM rounds WHERE id = $1 AND tenant_id = $2`, roundID, tenantID).Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, ErrRoundNotFound
		}
		return 0, fmt.Errorf("game: load round: %w", err)
	}
	return status, nil
}

func evaluateRoundBet(gameID, selection, resultCode string, stake int64) (bool, int64, error) {
	if !isDiceGame(gameID) {
		return false, 0, fmt.Errorf("game: no evaluator for game %q", gameID)
	}
	if stake <= 0 {
		return false, 0, errors.New("game: invalid stake")
	}
	if err := validateDiceSelection(selection); err != nil {
		return false, 0, err
	}
	if err := validateDiceResult(resultCode); err != nil {
		return false, 0, err
	}
	win, multiplier := Evaluate(selection, resultCode)
	if !win {
		return false, 0, nil
	}
	if multiplier > 0 && stake > math.MaxInt64/multiplier {
		return false, 0, errors.New("game: payout overflow")
	}
	return true, stake * multiplier, nil
}
