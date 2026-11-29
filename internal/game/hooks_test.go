package game

import (
	"context"
	"errors"
	"testing"
)

func TestSettleBetHookRetriesUntilDelivered(t *testing.T) {
	base, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, base, "t1", "round-1")

	var calls int
	var deliverErr error = errors.New("promo unavailable")
	var gotBetID, gotUserID, gotCurrency string
	s := NewStoreWithHooks(base.pool, base.catalog, Hooks{BetSettled: func(_ context.Context, tenantID, userID, betID, currency string, stakeMinor int64) error {
		calls++
		if deliverErr != nil {
			return deliverErr
		}
		if tenantID != "t1" || userID != "u1" || currency != "CNY" || stakeMinor != 1000 {
			t.Fatalf("hook args tenant=%s user=%s currency=%s stake=%d", tenantID, userID, currency, stakeMinor)
		}
		gotBetID, gotUserID, gotCurrency = betID, userID, currency
		return nil
	}})
	betID := mustPlaceBet(t, s, lg, "bet-key-1")

	if err := s.SettleBet(ctx, lg, "t1", betID, true, 2000); err == nil {
		t.Fatal("settle must fail while the hook fails")
	}
	if st := betStatusOf(t, base, betID); st != 2 {
		t.Fatalf("status after hook failure = %d, want 2 (accepted, retryable)", st)
	}

	deliverErr = nil
	if err := s.SettleBet(ctx, lg, "t1", betID, true, 2000); err != nil {
		t.Fatalf("settle retry: %v", err)
	}
	if st := betStatusOf(t, base, betID); st != 4 {
		t.Fatalf("status = %d, want 4 (settled)", st)
	}
	if calls != 2 || gotBetID != betID || gotUserID != "u1" || gotCurrency != "CNY" {
		t.Fatalf("hook calls=%d bet=%s user=%s currency=%s", calls, gotBetID, gotUserID, gotCurrency)
	}
	wantBalance(t, lg, walletID, 11000, 0)

	// A settled replay still delivers (dedupe happens in the hook implementation).
	if err := s.SettleBet(ctx, lg, "t1", betID, true, 2000); err != nil {
		t.Fatalf("settled replay: %v", err)
	}
	if calls != 3 {
		t.Fatalf("hook calls after replay=%d want 3", calls)
	}
	wantBalance(t, lg, walletID, 11000, 0)
}

func TestSettlementSweepRedrivesHook(t *testing.T) {
	base, lg := setupGame(t)
	ctx := context.Background()
	seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, base, "t1", "round-1")

	var deliverErr error = errors.New("promo unavailable")
	s := NewStoreWithHooks(base.pool, base.catalog, Hooks{BetSettled: func(context.Context, string, string, string, string, int64) error {
		return deliverErr
	}})
	betID := mustPlaceBet(t, s, lg, "bet-key-1")
	if err := s.SettleBet(ctx, lg, "t1", betID, false, 0); err == nil {
		t.Fatal("settle must fail while the hook fails")
	}

	stats, err := s.SweepUnfinishedSettlements(ctx, lg, 0)
	if err == nil || stats.Scanned != 1 || stats.Errors != 1 || stats.Finalized != 0 {
		t.Fatalf("sweep during outage stats=%+v err=%v", stats, err)
	}

	deliverErr = nil
	stats, err = s.SweepUnfinishedSettlements(ctx, lg, 0)
	if err != nil || stats.Scanned != 1 || stats.Finalized != 1 || stats.Errors != 0 {
		t.Fatalf("sweep after recovery stats=%+v err=%v", stats, err)
	}
	if st := betStatusOf(t, base, betID); st != 4 {
		t.Fatalf("status after sweep = %d, want 4", st)
	}
}
