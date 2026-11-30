package tablegame

import (
	"context"
	"errors"
	"testing"
)

type fakeBetPolicy struct {
	calls      int
	err        error
	tenantID   string
	userID     string
	currency   string
	stakeMinor int64
}

func (f *fakeBetPolicy) CheckBet(_ context.Context, tenantID, userID, currency string, stakeMinor int64) error {
	f.calls++
	f.tenantID, f.userID, f.currency, f.stakeMinor = tenantID, userID, currency, stakeMinor
	return f.err
}

func TestPlaceBetRunsBetPolicyForNewBetOnly(t *testing.T) {
	f := setupTableGame(t)
	f.createOpenRound(t, "rg-round", "rg-table", "speed-baccarat")
	f.wallet(t, "u1", 10000)
	policy := &fakeBetPolicy{}
	store := NewStore(f.pool, WithGameCatalog(f.catalog), WithBetPolicy(policy))
	ctx := context.Background()
	request := BetRequest{UserID: "u1", Selection: "player", StakeMinor: 1000, IdempotencyKey: "k1"}
	id1, err := store.PlaceBet(ctx, f.lg, "t1", "rg-round", request)
	if err != nil {
		t.Fatal(err)
	}
	if policy.calls != 1 {
		t.Fatalf("calls=%d", policy.calls)
	}
	if policy.tenantID != "t1" || policy.userID != "u1" || policy.currency != "CNY" || policy.stakeMinor != 1000 {
		t.Fatalf("policy args = %q/%q/%q/%d", policy.tenantID, policy.userID, policy.currency, policy.stakeMinor)
	}
	id2, err := store.PlaceBet(ctx, f.lg, "t1", "rg-round", request)
	if err != nil || id2 != id1 {
		t.Fatalf("replay id=%s err=%v", id2, err)
	}
	if policy.calls != 1 {
		t.Fatalf("replay must bypass policy, calls=%d", policy.calls)
	}
}

func TestPlaceBetRejectsWhenBetPolicyFails(t *testing.T) {
	f := setupTableGame(t)
	f.createOpenRound(t, "rg-reject-round", "rg-reject-table", "speed-baccarat")
	f.wallet(t, "u1", 10000)
	blocked := errors.New("blocked by policy")
	store := NewStore(f.pool, WithGameCatalog(f.catalog), WithBetPolicy(&fakeBetPolicy{err: blocked}))
	ctx := context.Background()
	_, err := store.PlaceBet(ctx, f.lg, "t1", "rg-reject-round", BetRequest{
		UserID: "u1", Selection: "player", StakeMinor: 1000, IdempotencyKey: "k-reject",
	})
	if !errors.Is(err, blocked) {
		t.Fatalf("err = %v, want policy error verbatim", err)
	}
	for _, table := range []string{"bets", "bet_idempotency"} {
		var n int
		if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("policy must run before claim/insert, %s rows=%d", table, n)
		}
	}
}
