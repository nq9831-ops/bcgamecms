package deposit

import (
	"context"
	"errors"
	"testing"
)

func TestCreditHookFailureLeavesOrderRetryable(t *testing.T) {
	base, lg := setupDepositFull(t)
	ctx := context.Background()

	var calls int
	deliverErr := errors.New("promo unavailable")
	var gotOrder, gotUser, gotCurrency string
	var gotCredit int64
	s := NewStoreWithHooks(base.pool, Hooks{Credited: func(_ context.Context, tenantID, userID, currency, orderID string, creditMinor int64) error {
		calls++
		if deliverErr != nil {
			return deliverErr
		}
		if tenantID != "t1" {
			t.Fatalf("hook tenant = %q", tenantID)
		}
		gotOrder, gotUser, gotCurrency, gotCredit = orderID, userID, currency, creditMinor
		return nil
	}})

	orderID, err := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "key-hook")
	if err != nil {
		t.Fatalf("create order: %v", err)
	}
	if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-hook", orderID, "paid", 1000); err == nil {
		t.Fatal("callback must fail while the credit hook fails")
	}
	var status int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id = $1`, orderID).Scan(&status); err != nil {
		t.Fatalf("read status: %v", err)
	}
	if status != 3 {
		t.Fatalf("status after hook failure = %d, want 3 (retryable)", status)
	}

	deliverErr = nil
	if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-hook", orderID, "paid", 1000); err != nil {
		t.Fatalf("callback retry: %v", err)
	}
	if calls != 2 || gotOrder != orderID || gotUser != "u1" || gotCurrency != "CNY" || gotCredit != 1000 {
		t.Fatalf("hook calls=%d args=%s/%s/%s/%d", calls, gotOrder, gotUser, gotCurrency, gotCredit)
	}
	if err := s.pool.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id = $1`, orderID).Scan(&status); err != nil {
		t.Fatalf("read status: %v", err)
	}
	if status != 4 {
		t.Fatalf("status after retry = %d, want 4", status)
	}

	// A duplicate callback on the credited order must not re-run the hook.
	if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-hook", orderID, "paid", 1000); err != nil {
		t.Fatalf("duplicate callback: %v", err)
	}
	if calls != 2 {
		t.Fatalf("hook calls after duplicate callback = %d want 2", calls)
	}

	walletID, err := lg.CreateAccount(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatalf("wallet: %v", err)
	}
	available, _, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatalf("balance: %v", err)
	}
	if available != 1000 {
		t.Fatalf("available = %d, want 1000 (credited exactly once)", available)
	}
}

func TestRetryUncreditedRedrivesCreditHook(t *testing.T) {
	base, lg := setupDepositFull(t)
	ctx := context.Background()

	deliverErr := errors.New("promo unavailable")
	var calls int
	s := NewStoreWithHooks(base.pool, Hooks{Credited: func(context.Context, string, string, string, string, int64) error {
		calls++
		return deliverErr
	}})

	orderID, err := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 500, "key-sweep-hook")
	if err != nil {
		t.Fatalf("create order: %v", err)
	}
	if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-sweep", orderID, "paid", 500); err == nil {
		t.Fatal("callback must fail while the credit hook fails")
	}

	scanned, credited, lastErr := s.RetryUncredited(ctx, lg, 0)
	if scanned != 1 || credited != 0 || lastErr == nil {
		t.Fatalf("sweep during outage scanned=%d credited=%d err=%v", scanned, credited, lastErr)
	}

	deliverErr = nil
	scanned, credited, lastErr = s.RetryUncredited(ctx, lg, 0)
	if lastErr != nil || scanned != 1 || credited != 1 {
		t.Fatalf("sweep after recovery scanned=%d credited=%d err=%v", scanned, credited, lastErr)
	}
	var status int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id = $1`, orderID).Scan(&status); err != nil {
		t.Fatalf("read status: %v", err)
	}
	if status != 4 {
		t.Fatalf("status after sweep = %d, want 4", status)
	}
	if calls != 3 {
		t.Fatalf("hook calls = %d want 3 (callback, outage sweep, recovery sweep)", calls)
	}
}
