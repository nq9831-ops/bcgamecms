// Package game implements the M2 minimal slice: place a bet on an instant
// round and settle it (win/lose) with ledger freeze/payout.
package game

import (
	"context"
	"errors"
	"fmt"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"
)

type Store struct {
	pool *pgxpool.Pool
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// PlaceBet freezes the stake (available -> frozen) and records a bet with its
// single bet_item. Idempotent on (tenant_id, idempotency_key).
//
// The bet row and the ledger freeze live in different schemas (ADR-002), so
// placement runs as a two-step saga: the idempotency claim commits first as the
// local credential, then the freeze posts under journal number "bet:<bet_id>".
// A same-key retry resumes whatever step a crashed attempt left unfinished:
// a missing bet row is inserted, an already committed freeze is not repeated.
func (s *Store) PlaceBet(ctx context.Context, lg *ledger.Store, tenantID, userID, roundID, gameID, tableID, currency string, stake int64, odds, betType, selection, idempotencyKey string) (string, error) {
	if stake <= 0 {
		return "", errors.New("game: stake must be positive")
	}

	// Fast path: the key already owns a bet id; complete or confirm it.
	var existingID string
	err := s.pool.QueryRow(ctx, `
		SELECT bet_id FROM bet_idempotency WHERE tenant_id = $1 AND idempotency_key = $2`,
		tenantID, idempotencyKey).Scan(&existingID)
	switch {
	case err == nil:
		return s.completeClaim(ctx, lg, tenantID, userID, roundID, gameID, tableID, currency, idempotencyKey, stake, odds, betType, selection, existingID)
	case !errors.Is(err, pgx.ErrNoRows):
		return "", fmt.Errorf("game: find existing bet: %w", err)
	}

	// Round must be open for betting (new claims only; healing retries skip
	// this so a claim that committed before lock keeps its bet).
	var roundStatus int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM rounds WHERE id = $1 AND tenant_id = $2`, roundID, tenantID).Scan(&roundStatus); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", errors.New("game: round not found")
		}
		return "", fmt.Errorf("game: round: %w", err)
	}
	if roundStatus != RoundStatusOpen {
		return "", errors.New("game: round not open for betting")
	}

	betID, err := s.claimBet(ctx, tenantID, idempotencyKey)
	if err != nil {
		return "", err
	}
	return s.completeClaim(ctx, lg, tenantID, userID, roundID, gameID, tableID, currency, idempotencyKey, stake, odds, betType, selection, betID)
}

// claimBet records the local credential for a new bet. The bet_id is generated
// before any money moves so a committed freeze always has a claim that
// references it. A concurrent duplicate adopts the winner's bet id.
func (s *Store) claimBet(ctx context.Context, tenantID, idempotencyKey string) (string, error) {
	betID := ulid.Make().String()
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO bet_idempotency (tenant_id, idempotency_key, bet_id)
		VALUES ($1, $2, $3)
		ON CONFLICT (tenant_id, idempotency_key) DO NOTHING`,
		tenantID, idempotencyKey, betID)
	if err != nil {
		return "", fmt.Errorf("game: claim bet: %w", err)
	}
	if tag.RowsAffected() == 0 {
		// A concurrent duplicate won the claim; adopt its bet id.
		if err := s.pool.QueryRow(ctx, `
			SELECT bet_id FROM bet_idempotency WHERE tenant_id = $1 AND idempotency_key = $2`,
			tenantID, idempotencyKey).Scan(&betID); err != nil {
			return "", fmt.Errorf("game: find claimed bet: %w", err)
		}
	}
	return betID, nil
}

// completeClaim serializes same-key retries behind a row lock on the claim,
// then finishes the saga: freeze the stake under journal "bet:<bet_id>" at most
// once and insert the bets/bet_items rows in the same local transaction.
func (s *Store) completeClaim(ctx context.Context, lg *ledger.Store, tenantID, userID, roundID, gameID, tableID, currency, idempotencyKey string, stake int64, odds, betType, selection, betID string) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("game: begin: %w", err)
	}
	defer tx.Rollback(ctx)

	// Lock the claim so concurrent retries resolve the freeze exactly once.
	if err := tx.QueryRow(ctx, `
		SELECT bet_id FROM bet_idempotency
		WHERE tenant_id = $1 AND idempotency_key = $2 FOR UPDATE`,
		tenantID, idempotencyKey).Scan(&betID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", errors.New("game: claim removed by a concurrent attempt, retry")
		}
		return "", fmt.Errorf("game: lock claim: %w", err)
	}

	// Already fully placed: nothing left to do.
	var placed bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM bets WHERE id = $1 AND tenant_id = $2)`,
		betID, tenantID).Scan(&placed); err != nil {
		return "", fmt.Errorf("game: check bet: %w", err)
	}
	if placed {
		if err := tx.Commit(ctx); err != nil {
			return "", fmt.Errorf("game: commit: %w", err)
		}
		return betID, nil
	}

	journalNo := "bet:" + betID
	frozen, err := lg.JournalExists(ctx, journalNo)
	if err != nil {
		// Cannot prove the freeze is absent, so keep the claim; a later retry
		// with the same key resolves it. Deleting here could orphan a freeze.
		return "", fmt.Errorf("game: check freeze state: %w", err)
	}

	// abandon drops the claim when the freeze provably never committed. If the
	// journal turns out to exist (an ambiguous Post), the claim is kept and the
	// caller retries to insert the bet rows.
	abandon := func(cause error) (string, error) {
		f, ferr := lg.JournalExists(ctx, journalNo)
		switch {
		case ferr != nil:
			return "", fmt.Errorf("game: %v (and freeze state unknown: %v)", cause, ferr)
		case f:
			if cerr := tx.Commit(ctx); cerr != nil {
				return "", fmt.Errorf("game: %v (and commit failed: %v)", cause, cerr)
			}
			return "", cause
		}
		if _, derr := tx.Exec(ctx, `
			DELETE FROM bet_idempotency WHERE tenant_id = $1 AND idempotency_key = $2`,
			tenantID, idempotencyKey); derr != nil {
			return "", fmt.Errorf("game: %v (and cleanup failed: %v)", cause, derr)
		}
		if cerr := tx.Commit(ctx); cerr != nil {
			return "", fmt.Errorf("game: %v (and cleanup commit failed: %v)", cause, cerr)
		}
		return "", cause
	}

	if !frozen {
		walletID, err := lg.CreateAccount(ctx, tenantID, userID, currency)
		if err != nil {
			return abandon(fmt.Errorf("game: wallet: %w", err))
		}
		// Advisory precheck; the ledger's non-negative balance trigger is the
		// authoritative guard against concurrent placements.
		available, _, _, _, err := lg.GetBalance(ctx, walletID)
		if err != nil {
			return abandon(fmt.Errorf("game: balance: %w", err))
		}
		if available < stake {
			return abandon(errors.New("game: insufficient balance"))
		}
		if _, err := lg.Post(ctx, ledger.PostParams{
			TenantID:     tenantID,
			JournalNo:    journalNo,
			BizType:      "bet",
			BizRef:       betID,
			Currency:     currency,
			OperatorType: 2,
			OperatorID:   userID,
			Entries: []ledger.Entry{
				{AccountID: walletID, Bucket: 1, Direction: "D", Amount: stake}, // available down
				{AccountID: walletID, Bucket: 2, Direction: "C", Amount: stake}, // frozen up
			},
		}); err != nil {
			committed, cerr := lg.JournalExists(ctx, journalNo)
			if cerr != nil || !committed {
				return abandon(fmt.Errorf("game: freeze stake: %w", err))
			}
			// The journal committed despite the error; fall through so the bet
			// rows are inserted instead of leaving a freeze without a bet.
		}
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO bets (id, tenant_id, user_id, round_id, game_id, table_id, currency, total_stake_minor, odds_snapshot, status)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		betID, tenantID, userID, roundID, gameID, tableID, currency, stake, fmt.Sprintf(`{"bet_type":"%s","odds":"%s"}`, betType, odds), BetStatusAccepted); err != nil {
		return "", fmt.Errorf("game: insert bet: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO bet_items (bet_id, item_no, placed_at, bet_type, selection, stake_minor, odds_snapshot)
		VALUES ($1, 1, now(), $2, $3, $4, $5)`,
		betID, betType, selection, stake, odds); err != nil {
		return "", fmt.Errorf("game: insert bet_item: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("game: commit: %w", err)
	}
	return betID, nil
}

// SettleBet settles an accepted bet. win=true credits payout to available;
// win=false forfeits the frozen stake to platform revenue.
//
// The payout journal and the bet status live in different schemas (ADR-002),
// so settlement is reentrant: a bet_settlements intent row pins win/payout
// (conflicting replays are rejected), "settle:<bet_id>" is posted at most once
// (JournalExists is the ground truth, a Post error leaves the bet accepted and
// retryable), and the status flips with a conditional update. Settling an
// already settled bet returns nil. The intent is written before the journal so
// a crash between the two can be replayed by the settlement sweep.
func (s *Store) SettleBet(ctx context.Context, lg *ledger.Store, tenantID, betID string, win bool, payout int64) error {
	var (
		userID   string
		currency string
		stake    int64
		status   int16
	)
	err := s.pool.QueryRow(ctx, `
		SELECT user_id, currency, total_stake_minor, status FROM bets WHERE id = $1 AND tenant_id = $2`,
		betID, tenantID).Scan(&userID, &currency, &stake, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New("game: bet not found")
	}
	if err != nil {
		return fmt.Errorf("game: load bet: %w", err)
	}
	if status == BetStatusSettled {
		return nil // already settled: idempotent success
	}
	if status != BetStatusAccepted {
		return errors.New("game: bet not in accepted status")
	}
	if win && payout < stake {
		return fmt.Errorf("game: payout %d below stake %d", payout, stake)
	}

	// Record the settlement intent (Saga local credential) before any money
	// moves. It pins win/payout: a replay with different parameters is refused,
	// and a crash before the journal below can be swept by replaying SettleBet.
	if err := s.recordSettlementIntent(ctx, tenantID, betID, win, payout); err != nil {
		return err
	}

	walletID, err := lg.CreateAccount(ctx, tenantID, userID, currency)
	if err != nil {
		return fmt.Errorf("game: wallet: %w", err)
	}
	revenueID, err := lg.EnsurePlatformAccount(ctx, tenantID, "PLATFORM_REVENUE", currency)
	if err != nil {
		return fmt.Errorf("game: revenue account: %w", err)
	}

	var entries []ledger.Entry
	itemStatus := int16(3) // lose
	if win {
		itemStatus = 2
		profit := payout - stake
		// unfreeze stake + credit payout to available; debit revenue for profit
		entries = []ledger.Entry{
			{AccountID: walletID, Bucket: 2, Direction: "D", Amount: stake},   // frozen down
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: payout},  // available up
			{AccountID: revenueID, Bucket: 1, Direction: "D", Amount: profit}, // revenue down
		}
	} else {
		// forfeit stake to revenue
		entries = []ledger.Entry{
			{AccountID: walletID, Bucket: 2, Direction: "D", Amount: stake},  // frozen down
			{AccountID: revenueID, Bucket: 1, Direction: "C", Amount: stake}, // revenue up
		}
	}

	// The journal is the ground truth for whether the payout committed; if it
	// is already there (crash window), the status update below still runs but
	// the ledger is not touched twice.
	settled, err := lg.JournalExists(ctx, "settle:"+betID)
	if err != nil {
		return fmt.Errorf("game: check settle state: %w", err)
	}
	if !settled {
		if _, err := lg.Post(ctx, ledger.PostParams{
			TenantID:     tenantID,
			JournalNo:    "settle:" + betID,
			BizType:      "payout",
			BizRef:       betID,
			Currency:     currency,
			OperatorType: 1,
			OperatorID:   "system",
			Entries:      entries,
		}); err != nil {
			// Status stays 2; the same call is safe to retry.
			return fmt.Errorf("game: settle ledger: %w", err)
		}
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("game: begin: %w", err)
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE bets SET status = $3, total_payout_minor = $4, net_win_minor = $4 - total_stake_minor, settled_at = now()
		WHERE id = $1 AND tenant_id = $2 AND status = $5`, betID, tenantID, BetStatusSettled, payout, BetStatusAccepted)
	if err != nil {
		return fmt.Errorf("game: mark settled: %w", err)
	}
	if tag.RowsAffected() == 0 {
		// A concurrent settle won the status flip; the payout journal is shared.
		var current int16
		if err := tx.QueryRow(ctx, `SELECT status FROM bets WHERE id = $1 AND tenant_id = $2`, betID, tenantID).Scan(&current); err != nil {
			return fmt.Errorf("game: reread bet status: %w", err)
		}
		if current == BetStatusSettled {
			if err := tx.Commit(ctx); err != nil {
				return fmt.Errorf("game: commit: %w", err)
			}
			return nil
		}
		return errors.New("game: bet not in accepted status")
	}
	if _, err := tx.Exec(ctx, `
		UPDATE bet_items SET status = $2, payout_minor = $3
		WHERE bet_id = $1 AND item_no = 1`,
		betID, itemStatus, payout); err != nil {
		return fmt.Errorf("game: update bet_item: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("game: commit: %w", err)
	}
	return nil
}

// recordSettlementIntent writes the bet's settlement intent if absent, then
// reads it back. The write is insert-once (bet_id is the primary key); the
// read-back comparison turns a conflicting reuse of the same bet into an error
// instead of silently paying a different amount.
func (s *Store) recordSettlementIntent(ctx context.Context, tenantID, betID string, win bool, payout int64) error {
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO bet_settlements (bet_id, tenant_id, win, payout_minor)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (bet_id) DO NOTHING`,
		betID, tenantID, win, payout); err != nil {
		return fmt.Errorf("game: record settlement intent: %w", err)
	}
	var storedWin bool
	var storedPayout int64
	if err := s.pool.QueryRow(ctx, `
		SELECT win, payout_minor FROM bet_settlements WHERE bet_id = $1 AND tenant_id = $2`,
		betID, tenantID).Scan(&storedWin, &storedPayout); err != nil {
		return fmt.Errorf("game: read settlement intent: %w", err)
	}
	if storedWin != win || storedPayout != payout {
		return fmt.Errorf("game: settlement intent mismatch for bet %s: stored win=%v payout=%d, requested win=%v payout=%d",
			betID, storedWin, storedPayout, win, payout)
	}
	return nil
}

// SettlementSweepStats summarizes one sweep run.
type SettlementSweepStats struct {
	Scanned   int
	Finalized int
	Errors    int
}

// SweepUnfinishedSettlements replays settlement for accepted bets that have a
// recorded intent (the settlement saga's local credential). It only re-drives
// SettleBet, which stays the single payout path and is reentrant; an intent
// whose parameters no longer pass validation fails that bet alone and the rest
// of the batch continues. The last error is returned alongside the stats.
func (s *Store) SweepUnfinishedSettlements(ctx context.Context, lg *ledger.Store, limit int) (SettlementSweepStats, error) {
	var stats SettlementSweepStats
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT b.id, b.tenant_id, st.win, st.payout_minor
		FROM bets b
		JOIN bet_settlements st ON st.bet_id = b.id
		WHERE b.status = $1
		ORDER BY b.id
		LIMIT $2`, BetStatusAccepted, limit)
	if err != nil {
		return stats, fmt.Errorf("game: scan unfinished settlements: %w", err)
	}
	defer rows.Close()

	type pendingSettlement struct {
		betID    string
		tenantID string
		win      bool
		payout   int64
	}
	var pending []pendingSettlement
	for rows.Next() {
		var p pendingSettlement
		if err := rows.Scan(&p.betID, &p.tenantID, &p.win, &p.payout); err != nil {
			return stats, fmt.Errorf("game: scan unfinished settlement: %w", err)
		}
		pending = append(pending, p)
	}
	if err := rows.Err(); err != nil {
		return stats, fmt.Errorf("game: iterate unfinished settlements: %w", err)
	}
	rows.Close()

	stats.Scanned = len(pending)
	var lastErr error
	for _, p := range pending {
		if err := s.SettleBet(ctx, lg, p.tenantID, p.betID, p.win, p.payout); err != nil {
			stats.Errors++
			lastErr = err
			continue
		}
		stats.Finalized++
	}
	return stats, lastErr
}
