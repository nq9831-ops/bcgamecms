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

// PlaceBet freezes the stake (available -> frozen), then records a bet and its
// single bet_item. Idempotent on (tenant_id, idempotency_key).
func (s *Store) PlaceBet(ctx context.Context, lg *ledger.Store, tenantID, userID, roundID, gameID, tableID, currency string, stake int64, odds, betType, selection, idempotencyKey string) (string, error) {
	if stake <= 0 {
		return "", errors.New("game: stake must be positive")
	}

	// Idempotency.
	var existingID string
	err := s.pool.QueryRow(ctx, `
		SELECT bet_id FROM bet_idempotency WHERE tenant_id = $1 AND idempotency_key = $2`,
		tenantID, idempotencyKey).Scan(&existingID)
	if err == nil {
		return existingID, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("game: find existing bet: %w", err)
	}

	// Round must be open for betting.
	var roundStatus int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM rounds WHERE id = $1 AND tenant_id = $2`, roundID, tenantID).Scan(&roundStatus); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", errors.New("game: round not found")
		}
		return "", fmt.Errorf("game: round: %w", err)
	}
	if roundStatus != 2 {
		return "", errors.New("game: round not open for betting")
	}

	// Freeze the stake.
	walletID, err := lg.CreateAccount(ctx, tenantID, userID, currency)
	if err != nil {
		return "", fmt.Errorf("game: wallet: %w", err)
	}
	available, _, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil {
		return "", fmt.Errorf("game: balance: %w", err)
	}
	if available < stake {
		return "", errors.New("game: insufficient balance")
	}
	if _, err := lg.Post(ctx, ledger.PostParams{
		TenantID:     tenantID,
		JournalNo:    "bet:" + idempotencyKey,
		BizType:      "bet",
		BizRef:       idempotencyKey,
		Currency:     currency,
		OperatorType: 2,
		OperatorID:   userID,
		Entries: []ledger.Entry{
			{AccountID: walletID, Bucket: 1, Direction: "D", Amount: stake},
			{AccountID: walletID, Bucket: 2, Direction: "C", Amount: stake},
		},
	}); err != nil {
		return "", fmt.Errorf("game: freeze stake: %w", err)
	}

	betID := ulid.Make().String()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("game: begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		INSERT INTO bets (id, tenant_id, user_id, round_id, game_id, table_id, currency, total_stake_minor, odds_snapshot, status)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9, 2)`,
		betID, tenantID, userID, roundID, gameID, tableID, currency, stake, fmt.Sprintf(`{"bet_type":"%s","odds":"%s"}`, betType, odds)); err != nil {
		return "", fmt.Errorf("game: insert bet: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO bet_items (bet_id, item_no, placed_at, bet_type, selection, stake_minor, odds_snapshot)
		VALUES ($1, 1, now(), $2, $3, $4, $5)`,
		betID, betType, selection, stake, odds); err != nil {
		return "", fmt.Errorf("game: insert bet_item: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO bet_idempotency (tenant_id, idempotency_key, bet_id)
		VALUES ($1, $2, $3)`, tenantID, idempotencyKey, betID); err != nil {
		return "", fmt.Errorf("game: insert idempotency: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("game: commit: %w", err)
	}
	return betID, nil
}

// SettleBet settles an accepted bet. win=true credits payout to available;
// win=false forfeits the frozen stake to platform revenue.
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
	if status != 2 {
		return errors.New("game: bet not in accepted status")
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
		return fmt.Errorf("game: settle ledger: %w", err)
	}

	tag, err := s.pool.Exec(ctx, `
		UPDATE bets SET status = 4, total_payout_minor = $3, net_win_minor = $3 - total_stake_minor, settled_at = now()
		WHERE id = $1 AND tenant_id = $2 AND status = 2`, betID, tenantID, payout)
	if err != nil {
		return fmt.Errorf("game: mark settled: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errors.New("game: bet already settled")
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE bet_items SET status = $2, payout_minor = $3
		WHERE bet_id = $1 AND item_no = 1`,
		betID, itemStatus, payout); err != nil {
		return fmt.Errorf("game: update bet_item: %w", err)
	}
	return nil
}
