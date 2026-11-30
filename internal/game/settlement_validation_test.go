package game

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestSettleBetTxSettledReplayRejectsConflictingIntent(t *testing.T) {
	base, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, base, "t1", "round-1")

	hookCalls := 0
	s := NewStoreWithHooks(base.pool, base.catalog, Hooks{BetSettled: func(context.Context, string, string, string, string, int64) error {
		hookCalls++
		return nil
	}})
	betID := mustPlaceBet(t, s, lg, "settled-intent-replay")
	if err := s.SettleBet(ctx, lg, "t1", betID, true, 2000); err != nil {
		t.Fatalf("first settle: %v", err)
	}

	for _, replay := range []struct {
		name      string
		win       bool
		payout    int64
		wantError string
	}{
		{name: "different payout", win: true, payout: 3000, wantError: "intent mismatch"},
		{name: "different outcome", win: false, payout: 0, wantError: "intent mismatch"},
		{name: "loss with payout", win: false, payout: 1, wantError: "payout"},
	} {
		t.Run(replay.name, func(t *testing.T) {
			tx, err := base.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			err = s.SettleBetTx(ctx, tx, lg, "t1", betID, replay.win, replay.payout)
			if err == nil || !strings.Contains(err.Error(), replay.wantError) {
				t.Fatalf("settled replay error = %v, want %s error", err, replay.wantError)
			}
		})
	}
	if hookCalls != 1 {
		t.Fatalf("hook calls = %d, want only the original settlement", hookCalls)
	}
	wantBalance(t, lg, walletID, 11000, 0)
}

func TestSettleBetTxSettledReplayRequiresIntent(t *testing.T) {
	base, lg := setupGame(t)
	ctx := context.Background()
	seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, base, "t1", "round-1")
	betID := mustPlaceBet(t, base, lg, "settled-missing-intent")
	if err := base.SettleBet(ctx, lg, "t1", betID, false, 0); err != nil {
		t.Fatalf("first settle: %v", err)
	}
	if _, err := base.pool.Exec(ctx, `DELETE FROM bet_settlements WHERE bet_id=$1`, betID); err != nil {
		t.Fatalf("remove intent: %v", err)
	}

	tx, err := base.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := base.SettleBetTx(ctx, tx, lg, "t1", betID, false, 0); err == nil {
		t.Fatal("settled replay without its immutable intent must be rejected")
	}
	if got := countRows(t, base, `SELECT count(*) FROM bet_settlements WHERE bet_id=$1`, betID); got != 0 {
		t.Fatalf("replay created a new intent: rows = %d, want 0", got)
	}
}

func TestSettleBetTxRejectsHistoricalLossPayoutBeforeHook(t *testing.T) {
	base, lg := setupGame(t)
	ctx := context.Background()
	seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, base, "t1", "round-1")
	betID := mustPlaceBet(t, base, lg, "historical-loss-payout")

	hookCalls := 0
	s := NewStoreWithHooks(base.pool, base.catalog, Hooks{BetSettled: func(context.Context, string, string, string, string, int64) error {
		hookCalls++
		return nil
	}})
	if _, err := base.pool.Exec(ctx, `
		UPDATE bets SET status=$1, total_payout_minor=1, net_win_minor=1-total_stake_minor, settled_at=now()
		WHERE id=$2`, BetStatusSettled, betID); err != nil {
		t.Fatal(err)
	}
	if _, err := base.pool.Exec(ctx, `
		INSERT INTO bet_settlements (bet_id,tenant_id,win,payout_minor) VALUES ($1,'t1',false,1)`, betID); err != nil {
		t.Fatal(err)
	}

	tx, err := base.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	err = s.SettleBetTx(ctx, tx, lg, "t1", betID, false, 1)
	if err == nil || !strings.Contains(err.Error(), "payout") {
		t.Fatalf("settled replay error = %v, want payout validation error", err)
	}
	if hookCalls != 0 {
		t.Fatalf("hook calls = %d, want 0 for an invalid historical settlement", hookCalls)
	}
}

func TestSettleRejectsNonzeroPayoutForLoss(t *testing.T) {
	for _, payout := range []int64{-1, 1, 1000} {
		t.Run(fmt.Sprint(payout), func(t *testing.T) {
			s, lg := setupGame(t)
			ctx := context.Background()
			walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
			seedRound(t, s, "t1", "round-1")
			betID := mustPlaceBet(t, s, lg, "loss-payout")

			err := s.SettleBet(ctx, lg, "t1", betID, false, payout)
			if err == nil || !strings.Contains(err.Error(), "payout") {
				t.Fatalf("loss payout %d error = %v, want payout validation error", payout, err)
			}
			if st := betStatusOf(t, s, betID); st != BetStatusAccepted {
				t.Fatalf("status = %d, want accepted", st)
			}
			if got := countRows(t, s, `SELECT count(*) FROM bet_settlements WHERE bet_id=$1`, betID); got != 0 {
				t.Fatalf("intent rows = %d, want 0", got)
			}
			if posted, err := lg.JournalExists(ctx, "settle:"+betID); err != nil || posted {
				t.Fatalf("settle journal posted=%v err=%v, want absent", posted, err)
			}
			wantBalance(t, lg, walletID, 9000, 1000)
		})
	}
}
