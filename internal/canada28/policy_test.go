package canada28

import (
	"context"
	"errors"
	"testing"
	"time"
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
	env := setup(t, nil)
	now := time.Now()
	env.seed(t, now.Add(-time.Hour), now.Add(time.Hour))
	env.create(t)
	policy := &fakeBetPolicy{}
	svc := NewService(env.pool, env.games, env.ledger, WithBetPolicy(policy))
	t.Cleanup(svc.Close)
	ctx := context.Background()
	input := PlaceBetInput{
		TenantID: "t1", UserID: "u1", PeriodID: "round-ca", Currency: "CNY",
		Selection: "big", StakeMinor: 1000, IdempotencyKey: "k1",
	}
	first, err := svc.PlaceBet(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if policy.calls != 1 {
		t.Fatalf("calls=%d", policy.calls)
	}
	if policy.tenantID != "t1" || policy.userID != "u1" || policy.currency != "CNY" || policy.stakeMinor != 1000 {
		t.Fatalf("policy args = %q/%q/%q/%d", policy.tenantID, policy.userID, policy.currency, policy.stakeMinor)
	}
	second, err := svc.PlaceBet(ctx, input)
	if err != nil || second.BetID != first.BetID {
		t.Fatalf("replay=%s err=%v", second.BetID, err)
	}
	if policy.calls != 1 {
		t.Fatalf("replay must bypass policy, calls=%d", policy.calls)
	}
}

func TestPlaceBetRejectsWhenBetPolicyFails(t *testing.T) {
	env := setup(t, nil)
	now := time.Now()
	env.seed(t, now.Add(-time.Hour), now.Add(time.Hour))
	env.create(t)
	blocked := errors.New("blocked by policy")
	svc := NewService(env.pool, env.games, env.ledger, WithBetPolicy(&fakeBetPolicy{err: blocked}))
	t.Cleanup(svc.Close)
	ctx := context.Background()
	_, err := svc.PlaceBet(ctx, PlaceBetInput{
		TenantID: "t1", UserID: "u1", PeriodID: "round-ca", Currency: "CNY",
		Selection: "big", StakeMinor: 1000, IdempotencyKey: "k-reject",
	})
	if !errors.Is(err, blocked) {
		t.Fatalf("err = %v, want policy error verbatim", err)
	}
	for _, table := range []string{"bets", "bet_idempotency"} {
		var n int
		if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("policy must run before odds/ledger actions, %s rows=%d", table, n)
		}
	}
}
