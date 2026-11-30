package aviator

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
	env := setupAviator(t, nil)
	policy := &fakeBetPolicy{}
	svc, err := NewService(env.pool, env.draws, env.wallet, WithGameCatalog(env.catalog), WithBetPolicy(policy))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{
		ID: "rg-aviator", TenantID: "t1", TableID: "table-1", PeriodNo: 1, RoundNo: 1,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour),
	}
	if _, err := svc.CreateRound(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	req := BetRequest{TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 1000, IdempotencyKey: "k1"}
	bet1, err := svc.PlaceBet(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if policy.calls != 1 {
		t.Fatalf("calls=%d", policy.calls)
	}
	if policy.tenantID != "t1" || policy.userID != "u1" || policy.currency != "CNY" || policy.stakeMinor != 1000 {
		t.Fatalf("policy args = %q/%q/%q/%d", policy.tenantID, policy.userID, policy.currency, policy.stakeMinor)
	}
	bet2, err := svc.PlaceBet(context.Background(), req)
	if err != nil || bet2.ID != bet1.ID {
		t.Fatalf("replay=%s err=%v", bet2.ID, err)
	}
	if policy.calls != 1 {
		t.Fatalf("replay must bypass policy, calls=%d", policy.calls)
	}
}

func TestPlaceBetRejectsWhenBetPolicyFails(t *testing.T) {
	env := setupAviator(t, nil)
	blocked := errors.New("blocked by policy")
	svc, err := NewService(env.pool, env.draws, env.wallet, WithGameCatalog(env.catalog), WithBetPolicy(&fakeBetPolicy{err: blocked}))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{
		ID: "rg-aviator-reject", TenantID: "t1", TableID: "table-1", PeriodNo: 1, RoundNo: 1,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour),
	}
	if _, err := svc.CreateRound(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	_, err = svc.PlaceBet(context.Background(), BetRequest{
		TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 1000, IdempotencyKey: "k-reject",
	})
	if !errors.Is(err, blocked) {
		t.Fatalf("err = %v, want policy error verbatim", err)
	}
	var n int
	if err := env.pool.QueryRow(context.Background(), `SELECT count(*) FROM aviator_bets`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("policy must run before insert, aviator_bets rows=%d", n)
	}
}
