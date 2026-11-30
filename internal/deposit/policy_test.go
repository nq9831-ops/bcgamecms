package deposit

import (
	"context"
	"errors"
	"testing"
)

type fakePolicy struct {
	calls int
	err   error
}

func (f *fakePolicy) CheckDeposit(context.Context, string, string, string, int64) error {
	f.calls++
	return f.err
}

func TestCreateDepositOrderRunsPolicyAfterIdempotentReplay(t *testing.T) {
	store := setupDeposit(t)
	policy := &fakePolicy{}
	store = store.WithCreatePolicy(policy)
	ctx := context.Background()
	id1, err := store.CreateDepositOrder(ctx, "t1", "u1", "bank_cn_01", "CNY", 1000, "k1")
	if err != nil {
		t.Fatal(err)
	}
	if policy.calls != 1 {
		t.Fatalf("calls=%d", policy.calls)
	}
	id2, err := store.CreateDepositOrder(ctx, "t1", "u1", "bank_cn_01", "CNY", 1000, "k1")
	if err != nil || id2 != id1 {
		t.Fatalf("replay id=%s err=%v", id2, err)
	}
	if policy.calls != 1 {
		t.Fatalf("replay must not run policy, calls=%d", policy.calls)
	}
}

func TestCreateDepositOrderRejectsWhenPolicyFails(t *testing.T) {
	store := setupDeposit(t).WithCreatePolicy(&fakePolicy{err: errors.New("blocked")})
	if _, err := store.CreateDepositOrder(context.Background(), "t1", "u1", "bank_cn_01", "CNY", 1000, "k2"); err == nil {
		t.Fatal("expected policy rejection")
	}
	var n int
	store.pool.QueryRow(context.Background(), `SELECT count(*) FROM deposit_orders`).Scan(&n)
	if n != 0 {
		t.Fatalf("policy must run before insert, rows=%d", n)
	}
}
