package tablegame

import (
	"context"
	"errors"
	"fmt"
	"math"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
)

// SettleRound evaluates every accepted bet against the sealed draw and posts
// ledger movements at most once per bet. The round row lock serializes
// concurrent settlers; a crash after ledger commit is healed by journal replay.
func (s *Store) SettleRound(ctx context.Context, lg *ledger.Store, tenantID, roundID string) (SettleStats, error) {
	var stats SettleStats
	if lg == nil {
		return stats, errors.New("tablegame: ledger is required")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return stats, fmt.Errorf("tablegame: begin settle: %w", err)
	}
	defer tx.Rollback(ctx)

	var status RoundStatus
	if err := tx.QueryRow(ctx, `SELECT status FROM table_rounds WHERE id = $1 AND tenant_id = $2 FOR UPDATE`, roundID, tenantID).Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return stats, ErrRoundNotFound
		}
		return stats, fmt.Errorf("tablegame: lock settle round: %w", err)
	}
	if status == StatusSettled {
		return stats, tx.Commit(ctx)
	}
	if status != StatusDrawing {
		return stats, invalidTransition(status, StatusSettled)
	}

	round, err := getRound(ctx, tx, tenantID, roundID)
	if err != nil {
		return stats, err
	}
	if round.Result == nil {
		return stats, errors.New("tablegame: drawing round has no sealed result")
	}
	game, err := ResolveGame(round.GameID)
	if err != nil {
		return stats, err
	}
	engine, err := NewEngine(game)
	if err != nil {
		return stats, err
	}

	rows, err := tx.Query(ctx, `
		SELECT b.id, b.user_id, b.currency, b.total_stake_minor, bi.selection
		FROM bets b JOIN bet_items bi ON bi.bet_id = b.id AND bi.item_no = 1
		WHERE b.tenant_id = $1 AND b.round_id = $2 AND b.status = 2
		ORDER BY b.id`, tenantID, roundID)
	if err != nil {
		return stats, fmt.Errorf("tablegame: scan settle bets: %w", err)
	}
	type pendingBet struct {
		id, userID, currency, selection string
		stake                           int64
	}
	var pending []pendingBet
	for rows.Next() {
		var bet pendingBet
		if err := rows.Scan(&bet.id, &bet.userID, &bet.currency, &bet.stake, &bet.selection); err != nil {
			rows.Close()
			return stats, fmt.Errorf("tablegame: scan settle bet: %w", err)
		}
		pending = append(pending, bet)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return stats, fmt.Errorf("tablegame: iterate settle bets: %w", err)
	}
	rows.Close()
	stats.Scanned = len(pending)

	for _, bet := range pending {
		evaluation, err := engine.Evaluate(round.Result.Draw, bet.selection)
		if err != nil {
			return stats, fmt.Errorf("tablegame: evaluate bet %s: %w", bet.id, err)
		}
		if evaluation.PayoutMultiplier > 0 && bet.stake > math.MaxInt64/evaluation.PayoutMultiplier {
			return stats, fmt.Errorf("tablegame: payout overflow for bet %s", bet.id)
		}
		payout := bet.stake * evaluation.PayoutMultiplier / 100
		if err := recordTableSettlementIntent(ctx, tx, tenantID, bet.id, evaluation.Won || evaluation.Push, payout); err != nil {
			return stats, err
		}
		if err := postTableSettlement(ctx, lg, tenantID, bet, evaluation, payout); err != nil {
			return stats, err
		}
		itemStatus := int16(3)
		switch {
		case evaluation.Push:
			itemStatus = 4
		case evaluation.Won:
			itemStatus = 2
		}
		if _, err := tx.Exec(ctx, `
			UPDATE bets SET status = 4, total_payout_minor = $3, net_win_minor = $3 - total_stake_minor, settled_at = now()
			WHERE id = $1 AND tenant_id = $2 AND status = 2`, bet.id, tenantID, payout); err != nil {
			return stats, fmt.Errorf("tablegame: mark bet settled: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE bet_items SET status = $2::smallint, payout_minor = $3 WHERE bet_id = $1 AND item_no = 1`,
			bet.id, itemStatus, payout); err != nil {
			return stats, fmt.Errorf("tablegame: mark bet item settled: %w", err)
		}
		stats.Settled++
	}

	if _, err := tx.Exec(ctx, `
		UPDATE table_rounds SET status = 'settled', settled_at = now()
		WHERE id = $1 AND tenant_id = $2 AND status = 'drawing'`, roundID, tenantID); err != nil {
		return stats, fmt.Errorf("tablegame: mark round settled: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return stats, fmt.Errorf("tablegame: commit settle: %w", err)
	}
	return stats, nil
}

func recordTableSettlementIntent(ctx context.Context, tx pgx.Tx, tenantID, betID string, win bool, payout int64) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO bet_settlements (bet_id, tenant_id, win, payout_minor)
		VALUES ($1,$2,$3,$4) ON CONFLICT (bet_id) DO NOTHING`, betID, tenantID, win, payout); err != nil {
		return fmt.Errorf("tablegame: record settlement intent: %w", err)
	}
	var storedWin bool
	var storedPayout int64
	if err := tx.QueryRow(ctx, `SELECT win, payout_minor FROM bet_settlements WHERE bet_id = $1 AND tenant_id = $2`, betID, tenantID).Scan(&storedWin, &storedPayout); err != nil {
		return fmt.Errorf("tablegame: read settlement intent: %w", err)
	}
	if storedWin != win || storedPayout != payout {
		return fmt.Errorf("tablegame: settlement intent mismatch for bet %s", betID)
	}
	return nil
}

func postTableSettlement(ctx context.Context, lg *ledger.Store, tenantID string, bet struct {
	id, userID, currency, selection string
	stake                           int64
}, evaluation Evaluation, payout int64) error {
	journalNo := "tablegame:settle:" + bet.id
	posted, err := lg.JournalExists(ctx, journalNo)
	if err != nil {
		return err
	}
	if posted {
		return nil
	}
	walletID, err := lg.CreateAccount(ctx, tenantID, bet.userID, bet.currency)
	if err != nil {
		return fmt.Errorf("tablegame: settle wallet: %w", err)
	}
	entries := []ledger.Entry{{AccountID: walletID, Bucket: 2, Direction: "D", Amount: bet.stake}}
	if evaluation.Won || evaluation.Push {
		entries = append(entries, ledger.Entry{AccountID: walletID, Bucket: 1, Direction: "C", Amount: payout})
		if profit := payout - bet.stake; profit > 0 {
			revenueID, err := lg.EnsurePlatformAccount(ctx, tenantID, "PLATFORM_REVENUE", bet.currency)
			if err != nil {
				return fmt.Errorf("tablegame: settle revenue: %w", err)
			}
			entries = append(entries, ledger.Entry{AccountID: revenueID, Bucket: 1, Direction: "D", Amount: profit})
		}
	} else if !evaluation.Push {
		revenueID, err := lg.EnsurePlatformAccount(ctx, tenantID, "PLATFORM_REVENUE", bet.currency)
		if err != nil {
			return fmt.Errorf("tablegame: settle revenue: %w", err)
		}
		entries = append(entries, ledger.Entry{AccountID: revenueID, Bucket: 1, Direction: "C", Amount: bet.stake})
	}
	_, err = lg.Post(ctx, ledger.PostParams{
		TenantID: tenantID, JournalNo: journalNo, BizType: "payout", BizRef: bet.id, Currency: bet.currency,
		OperatorType: 1, OperatorID: "system", Entries: entries,
	})
	return err
}
