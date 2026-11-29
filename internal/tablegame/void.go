package tablegame

import (
	"context"
	"errors"
	"fmt"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
)

// VoidRound refunds accepted stakes or reverses settled payouts, then marks the
// round voided. All retries are idempotent through ledger journal numbers and
// conditional bet status updates.
func (s *Store) VoidRound(ctx context.Context, lg *ledger.Store, tenantID, roundID string) (VoidStats, error) {
	var stats VoidStats
	if lg == nil {
		return stats, errors.New("tablegame: ledger is required")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return stats, fmt.Errorf("tablegame: begin void: %w", err)
	}
	defer tx.Rollback(ctx)
	var status RoundStatus
	if err := tx.QueryRow(ctx, `SELECT status FROM table_rounds WHERE id = $1 AND tenant_id = $2 FOR UPDATE`, roundID, tenantID).Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return stats, ErrRoundNotFound
		}
		return stats, fmt.Errorf("tablegame: lock void round: %w", err)
	}
	if status == StatusVoided {
		return stats, tx.Commit(ctx)
	}
	if !status.Valid() {
		return stats, invalidTransition(status, StatusVoided)
	}

	if status == StatusSettled {
		rows, err := tx.Query(ctx, `
			SELECT id, user_id, currency, total_stake_minor, total_payout_minor
			FROM bets WHERE tenant_id = $1 AND round_id = $2 AND status = 4 ORDER BY id`, tenantID, roundID)
		if err != nil {
			return stats, fmt.Errorf("tablegame: scan void bets: %w", err)
		}
		var pending []settledTableBet
		for rows.Next() {
			var bet settledTableBet
			if err := rows.Scan(&bet.id, &bet.userID, &bet.currency, &bet.stake, &bet.payout); err != nil {
				rows.Close()
				return stats, fmt.Errorf("tablegame: scan void bet: %w", err)
			}
			pending = append(pending, bet)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return stats, fmt.Errorf("tablegame: iterate void bets: %w", err)
		}
		rows.Close()
		stats.Scanned = len(pending)
		if err := preflightTableVoidBalances(ctx, lg, tenantID, pending); err != nil {
			stats.Errors++
			return stats, err
		}
		for _, bet := range pending {
			if err := reverseTableSettlement(ctx, lg, tenantID, bet.id, bet.userID, bet.currency, bet.stake, bet.payout); err != nil {
				stats.Errors++
				return stats, fmt.Errorf("tablegame: reverse settled bet %s: %w", bet.id, err)
			}
			if _, err := tx.Exec(ctx, `UPDATE bets SET status = 6 WHERE id = $1 AND tenant_id = $2 AND status = 4`, bet.id, tenantID); err != nil {
				return stats, fmt.Errorf("tablegame: mark void bet: %w", err)
			}
			if _, err := tx.Exec(ctx, `UPDATE bet_items SET status = 5 WHERE bet_id = $1 AND status IN (2,3,4)`, bet.id); err != nil {
				return stats, fmt.Errorf("tablegame: mark void item: %w", err)
			}
			stats.Reversed++
		}
	} else {
		rows, err := tx.Query(ctx, `
			SELECT id, user_id, currency, total_stake_minor
			FROM bets WHERE tenant_id = $1 AND round_id = $2 AND status = 2 ORDER BY id`, tenantID, roundID)
		if err != nil {
			return stats, fmt.Errorf("tablegame: scan refund bets: %w", err)
		}
		type acceptedBet struct {
			id, userID, currency string
			stake                int64
		}
		var pending []acceptedBet
		for rows.Next() {
			var bet acceptedBet
			if err := rows.Scan(&bet.id, &bet.userID, &bet.currency, &bet.stake); err != nil {
				rows.Close()
				return stats, fmt.Errorf("tablegame: scan refund bet: %w", err)
			}
			pending = append(pending, bet)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return stats, fmt.Errorf("tablegame: iterate refund bets: %w", err)
		}
		rows.Close()
		stats.Scanned = len(pending)
		for _, bet := range pending {
			if err := refundTableFreeze(ctx, lg, tenantID, bet.userID, bet.currency, bet.id, bet.stake); err != nil {
				return stats, fmt.Errorf("tablegame: refund bet %s: %w", bet.id, err)
			}
			if _, err := tx.Exec(ctx, `UPDATE bets SET status = 5, settled_at = now() WHERE id = $1 AND tenant_id = $2 AND status = 2`, bet.id, tenantID); err != nil {
				return stats, fmt.Errorf("tablegame: mark refund bet: %w", err)
			}
			if _, err := tx.Exec(ctx, `UPDATE bet_items SET status = 5 WHERE bet_id = $1 AND status = 1`, bet.id); err != nil {
				return stats, fmt.Errorf("tablegame: mark refund item: %w", err)
			}
			stats.Refunded++
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE table_rounds SET status = 'voided', voided_at = now()
		WHERE id = $1 AND tenant_id = $2`, roundID, tenantID); err != nil {
		return stats, fmt.Errorf("tablegame: mark round voided: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return stats, fmt.Errorf("tablegame: commit void: %w", err)
	}
	return stats, nil
}

type settledTableBet struct {
	id, userID, currency string
	stake, payout        int64
}

func preflightTableVoidBalances(ctx context.Context, lg *ledger.Store, tenantID string, bets []settledTableBet) error {
	required := make(map[int64]int64)
	users := make(map[int64]string)
	for _, bet := range bets {
		if bet.payout <= bet.stake {
			continue
		}
		walletID, err := lg.CreateAccount(ctx, tenantID, bet.userID, bet.currency)
		if err != nil {
			return fmt.Errorf("tablegame: void preflight wallet: %w", err)
		}
		required[walletID] += bet.payout - bet.stake
		users[walletID] = bet.userID
	}
	for walletID, amount := range required {
		available, _, _, _, err := lg.GetBalance(ctx, walletID)
		if err != nil {
			return fmt.Errorf("tablegame: void preflight balance: %w", err)
		}
		if available < amount {
			return fmt.Errorf("%w: user %s needs %d, available %d", ErrVoidInsufficientBalance, users[walletID], amount, available)
		}
	}
	return nil
}

func reverseTableSettlement(ctx context.Context, lg *ledger.Store, tenantID, betID, userID, currency string, stake, payout int64) error {
	if payout == stake {
		return nil
	}
	journalNo := "tablegame:void:" + betID
	posted, err := lg.JournalExists(ctx, journalNo)
	if err != nil || posted {
		return err
	}
	var entries []ledger.Entry
	switch {
	case payout > stake:
		walletID, err := lg.CreateAccount(ctx, tenantID, userID, currency)
		if err != nil {
			return err
		}
		revenueID, err := lg.EnsurePlatformAccount(ctx, tenantID, "PLATFORM_REVENUE", currency)
		if err != nil {
			return err
		}
		profit := payout - stake
		entries = []ledger.Entry{
			{AccountID: walletID, Bucket: 1, Direction: "D", Amount: profit},
			{AccountID: revenueID, Bucket: 1, Direction: "C", Amount: profit},
		}
	case payout == 0:
		walletID, err := lg.CreateAccount(ctx, tenantID, userID, currency)
		if err != nil {
			return err
		}
		revenueID, err := lg.EnsurePlatformAccount(ctx, tenantID, "PLATFORM_REVENUE", currency)
		if err != nil {
			return err
		}
		entries = []ledger.Entry{
			{AccountID: revenueID, Bucket: 1, Direction: "D", Amount: stake},
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: stake},
		}
	default:
		return fmt.Errorf("tablegame: invalid settled payout %d for stake %d", payout, stake)
	}
	_, err = lg.Post(ctx, ledger.PostParams{
		TenantID: tenantID, JournalNo: journalNo, BizType: "void", BizRef: betID, Currency: currency,
		OperatorType: 1, OperatorID: "system", Entries: entries,
	})
	return err
}
