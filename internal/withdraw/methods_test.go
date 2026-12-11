package withdraw

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
)

func TestListWithdrawMethodsUsesTenantCurrencyAndStatusConfiguration(t *testing.T) {
	const dsn = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=w30_withdraw_methods"
	pool := mustPool(t, os.Getenv("TEST_WITHDRAW_DATABASE_URL"), dsn)
	t.Cleanup(pool.Close)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS w30_withdraw_methods CASCADE; CREATE SCHEMA w30_withdraw_methods; SET search_path = w30_withdraw_methods;"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS w30_withdraw_methods CASCADE") })
	for _, name := range []string{"001_init.sql", "002_payout.sql", "003_payee_display.sql", "004_payee_verifications.sql", "005_withdraw_methods.sql", "007_withdrawal_method_id.sql"} {
		body, err := os.ReadFile("../../db/withdraw/migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	store := NewStore(pool)
	methods, err := store.ListWithdrawMethods(ctx, "t1", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	if len(methods) != 4 {
		t.Fatalf("methods=%+v want four seeded CNY methods", methods)
	}
	var bank Method
	for _, method := range methods {
		if method.Code == "bank" {
			bank = method
			break
		}
	}
	if bank.Code != "bank" || bank.Name != "银行卡" || bank.MinMinor != 100 || bank.MaxMinor != 100000000 || bank.FeeBP != 0 || bank.ETAMinutes != 30 {
		t.Fatalf("bank method=%+v", bank)
	}
	methods, err = store.ListWithdrawMethods(ctx, "t1", "USD")
	if err != nil || methods == nil || len(methods) != 0 {
		t.Fatalf("USD methods=%+v err=%v", methods, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE withdraw_methods SET status=2 WHERE code='bank'`); err != nil {
		t.Fatal(err)
	}
	methods, err = store.ListWithdrawMethods(ctx, "t1", "CNY")
	if err != nil || len(methods) != 3 {
		t.Fatalf("active methods=%+v err=%v", methods, err)
	}
}

func TestCreateWithdrawalWithMethodUsesConfiguredFeeAndLimits(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	payeeID := seedPayee(t, s, "t1", "u1")
	if _, err := s.pool.Exec(ctx, `UPDATE withdraw_methods SET min_minor=100, max_minor=2000, fee_bp=125, fee_minor=7 WHERE id='wm-bank-cny'`); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		amount int64
		fee    int64
	}{
		{100, 8},
		{1000, 19},
		{2000, 32},
	} {
		key := fmt.Sprintf("method-fee-%d", tc.amount)
		orderID, fee, err := s.CreateWithdrawalOrderWithMethod(ctx, lg, "t1", "u1", payeeID, "wm-bank-cny", "CNY", tc.amount, key)
		if err != nil {
			t.Fatalf("create amount %d: %v", tc.amount, err)
		}
		if orderID == "" || fee != tc.fee {
			t.Fatalf("create amount %d returned order %q fee %d, want fee %d", tc.amount, orderID, fee, tc.fee)
		}
		var stored int64
		if err := s.pool.QueryRow(ctx, `SELECT fee_minor FROM withdrawal_orders WHERE id=$1`, orderID).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if stored != tc.fee {
			t.Fatalf("stored fee for amount %d = %d, want %d", tc.amount, stored, tc.fee)
		}
	}

	for _, amount := range []int64{99, 2001} {
		if _, _, err := s.CreateWithdrawalOrderWithMethod(ctx, lg, "t1", "u1", payeeID, "wm-bank-cny", "CNY", amount, fmt.Sprintf("outside-%d", amount)); err == nil {
			t.Fatalf("amount %d outside method limits was accepted", amount)
		}
	}
	var orders int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM withdrawal_orders`).Scan(&orders); err != nil {
		t.Fatal(err)
	}
	if orders != 3 {
		t.Fatalf("orders = %d, want 3 valid orders", orders)
	}
	available, frozen, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil || available != 6900 || frozen != 3100 {
		t.Fatalf("balance = %d/%d, err=%v, want 6900/3100", available, frozen, err)
	}
}

func TestCreateWithdrawalWithMethodReplayUsesOriginalOrderAfterMethodChanges(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	payeeID := seedPayee(t, s, "t1", "u1")
	if _, err := s.pool.Exec(ctx, `UPDATE withdraw_methods SET fee_bp=125, fee_minor=7 WHERE id='wm-bank-cny'`); err != nil {
		t.Fatal(err)
	}
	orderID, fee, err := s.CreateWithdrawalOrderWithMethod(ctx, lg, "t1", "u1", payeeID, "wm-bank-cny", "CNY", 1000, "method-replay")
	if err != nil || fee != 19 {
		t.Fatalf("first create order=%q fee=%d err=%v", orderID, fee, err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE withdraw_methods SET status=2, min_minor=2000, max_minor=3000, fee_bp=500, fee_minor=20 WHERE id='wm-bank-cny'`); err != nil {
		t.Fatal(err)
	}

	replayedID, replayedFee, err := s.CreateWithdrawalOrderWithMethod(ctx, lg, "t1", "u1", payeeID, "wm-bank-cny", "CNY", 1000, "method-replay")
	if err != nil {
		t.Fatalf("replay after method change: %v", err)
	}
	if replayedID != orderID || replayedFee != 19 {
		t.Fatalf("replay order=%q fee=%d, want original %q/19", replayedID, replayedFee, orderID)
	}
	available, frozen, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil || available != 9000 || frozen != 1000 {
		t.Fatalf("balance after replay = %d/%d, err=%v, want 9000/1000", available, frozen, err)
	}
}

func TestCreateWithdrawalWithMethodReplayConflictPrecedesCurrentLimits(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	payeeID := seedPayee(t, s, "t1", "u1")
	if _, _, err := s.CreateWithdrawalOrderWithMethod(ctx, lg, "t1", "u1", payeeID, "wm-bank-cny", "CNY", 1000, "method-conflict"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE withdraw_methods SET min_minor=2000, max_minor=3000 WHERE id='wm-bank-cny'`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CreateWithdrawalOrderWithMethod(ctx, lg, "t1", "u1", payeeID, "wm-bank-cny", "CNY", 1001, "method-conflict"); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("changed payload replay error = %v, want ErrIdempotencyConflict", err)
	}
}
