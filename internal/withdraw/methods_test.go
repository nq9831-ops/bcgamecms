package withdraw

import (
	"context"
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
	for _, name := range []string{"001_init.sql", "002_payout.sql", "003_payee_display.sql", "004_payee_verifications.sql", "005_withdraw_methods.sql"} {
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
