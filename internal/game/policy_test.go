package game

import (
	"context"
	"testing"
)

type fakeBetPolicy struct {
	calls int
	err   error
}

func (f *fakeBetPolicy) CheckBet(context.Context, string, string, string, int64) error {
	f.calls++
	return f.err
}

func TestPlaceBetRunsPolicyForNewBetOnly(t *testing.T) {
	store, lg := setupGame(t)
	seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, store, "t1", "round-1")
	policy := &fakeBetPolicy{}
	store = store.WithBetPolicy(policy)
	ctx := context.Background()
	id1, err := store.PlaceBet(ctx, lg, "t1", "u1", "round-1", "game-1", "table-1", "CNY", 1000, "2.00", "main.player", "player", "k1")
	if err != nil {
		t.Fatal(err)
	}
	if policy.calls != 1 {
		t.Fatalf("calls=%d", policy.calls)
	}
	id2, err := store.PlaceBet(ctx, lg, "t1", "u1", "round-1", "game-1", "table-1", "CNY", 1000, "2.00", "main.player", "player", "k1")
	if err != nil || id2 != id1 {
		t.Fatalf("replay=%s err=%v", id2, err)
	}
	if policy.calls != 1 {
		t.Fatalf("replay must bypass policy, calls=%d", policy.calls)
	}
}
