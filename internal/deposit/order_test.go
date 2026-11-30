package deposit

import (
	"context"
	"os"
	"strings"
	"testing"
)

const orderDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=deposit"

func setupDeposit(t *testing.T) *Store {
	t.Helper()
	pool := mustPool(t, os.Getenv("TEST_DEPOSIT_DATABASE_URL"), orderDSN)
	t.Cleanup(pool.Close)
	unlock := lockDepositSchema(t, pool)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS deposit CASCADE; CREATE SCHEMA deposit;"); err != nil {
		t.Fatalf("reset schema: %v", err)
	}
	for _, name := range []string{"001_init.sql", "002_diffs.sql"} {
		migration, err := os.ReadFile("../../db/deposit/migrations/" + name)
		if err != nil {
			pool.Close()
			t.Fatalf("read migration %s: %v", name, err)
		}
		if _, err := pool.Exec(ctx, string(migration)); err != nil {
			pool.Close()
			t.Fatalf("apply migration %s: %v", name, err)
		}
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
		VALUES ('bank_cn_01', 't1', 'bank_cn_01', 'bank', 'CNY', 1, 100000000)`); err != nil {
		t.Fatalf("seed channel: %v", err)
	}
	t.Cleanup(unlock)
	return NewStore(pool)
}

func TestCreateDepositOrderIdempotent(t *testing.T) {
	s := setupDeposit(t)
	ctx := context.Background()

	id1, err := s.CreateDepositOrder(ctx, "t1", "u1", "bank_cn_01", "CNY", 100000, "key-1")
	if err != nil {
		t.Fatalf("first CreateDepositOrder: %v", err)
	}
	id2, err := s.CreateDepositOrder(ctx, "t1", "u1", "bank_cn_01", "CNY", 100000, "key-1")
	if err != nil {
		t.Fatalf("second CreateDepositOrder: %v", err)
	}
	if id1 != id2 {
		t.Fatalf("CreateDepositOrder not idempotent: %s vs %s", id1, id2)
	}
}

func TestCreateDepositOrderRejectsIdempotencyPayloadConflict(t *testing.T) {
	s := setupDeposit(t)
	ctx := context.Background()
	originalID, err := s.CreateDepositOrder(ctx, "t1", "u1", "bank_cn_01", "CNY", 100000, "key-conflict")
	if err != nil {
		t.Fatalf("first CreateDepositOrder: %v", err)
	}
	for _, tc := range []struct {
		name, userID, channelID, currency string
		amountMinor                       int64
	}{
		{"amount", "u1", "bank_cn_01", "CNY", 100001},
		{"currency", "u1", "bank_cn_01", "USD", 100000},
		{"channel", "u1", "missing-channel", "CNY", 100000},
		{"user", "u2", "bank_cn_01", "CNY", 100000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.CreateDepositOrder(ctx, "t1", tc.userID, tc.channelID, tc.currency, tc.amountMinor, "key-conflict"); err == nil || !strings.Contains(err.Error(), "idempotency key payload conflict") {
				t.Fatalf("conflicting retry error = %v, want idempotency payload conflict", err)
			}
		})
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM deposit_orders WHERE tenant_id='t1' AND idempotency_key='key-conflict'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("orders = %d, want 1", count)
	}
	if again, err := s.CreateDepositOrder(ctx, "t1", "u1", "bank_cn_01", "CNY", 100000, "key-conflict"); err != nil || again != originalID {
		t.Fatalf("same-body replay = %q, %v; want %q, nil", again, err, originalID)
	}
}

func TestCreateDepositOrderDistinctKeys(t *testing.T) {
	s := setupDeposit(t)
	ctx := context.Background()

	id1, err := s.CreateDepositOrder(ctx, "t1", "u1", "bank_cn_01", "CNY", 100000, "key-a")
	if err != nil {
		t.Fatalf("first CreateDepositOrder: %v", err)
	}
	id2, err := s.CreateDepositOrder(ctx, "t1", "u1", "bank_cn_01", "CNY", 100000, "key-b")
	if err != nil {
		t.Fatalf("second CreateDepositOrder: %v", err)
	}
	if id1 == id2 {
		t.Fatalf("distinct idempotency keys returned same order id: %s", id1)
	}
}

func TestCreateDepositOrderRejectsZeroAmount(t *testing.T) {
	s := setupDeposit(t)
	ctx := context.Background()

	if _, err := s.CreateDepositOrder(ctx, "t1", "u1", "bank_cn_01", "CNY", 0, "key-zero"); err == nil {
		t.Fatal("CreateDepositOrder with amount_minor=0 must fail")
	}
}

func TestCreateDepositOrderRejectsUnknownChannel(t *testing.T) {
	s := setupDeposit(t)
	ctx := context.Background()

	if _, err := s.CreateDepositOrder(ctx, "t1", "u1", "no_such_channel", "CNY", 100000, "key-chan"); err == nil {
		t.Fatal("CreateDepositOrder with unknown channel must fail")
	}
}

func TestCreateDepositOrderValidatesChannelConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name      string
		tenantID  string
		currency  string
		status    int16
		min       int64
		max       int64
		amount    int64
		wantError bool
	}{
		{name: "other tenant", tenantID: "t2", currency: "CNY", status: 1, min: 100, max: 1000, amount: 500, wantError: true},
		{name: "other currency", tenantID: "t1", currency: "USD", status: 1, min: 100, max: 1000, amount: 500, wantError: true},
		{name: "disabled", tenantID: "t1", currency: "CNY", status: 2, min: 100, max: 1000, amount: 500, wantError: true},
		{name: "maintenance", tenantID: "t1", currency: "CNY", status: 3, min: 100, max: 1000, amount: 500, wantError: true},
		{name: "below minimum", tenantID: "t1", currency: "CNY", status: 1, min: 100, max: 1000, amount: 99, wantError: true},
		{name: "above maximum", tenantID: "t1", currency: "CNY", status: 1, min: 100, max: 1000, amount: 1001, wantError: true},
		{name: "minimum boundary", tenantID: "t1", currency: "CNY", status: 1, min: 100, max: 1000, amount: 100},
		{name: "maximum boundary", tenantID: "t1", currency: "CNY", status: 1, min: 100, max: 1000, amount: 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := setupDeposit(t)
			ctx := context.Background()
			if _, err := s.pool.Exec(ctx, `
				UPDATE payment_channels SET tenant_id='t1', currency='CNY', status=$1, min_minor=$2, max_minor=$3
				WHERE id='bank_cn_01'`, tc.status, tc.min, tc.max); err != nil {
				t.Fatal(err)
			}
			_, err := s.CreateDepositOrder(ctx, tc.tenantID, "u1", "bank_cn_01", tc.currency, tc.amount, "key-config")
			if tc.wantError {
				if err == nil {
					t.Fatal("invalid channel configuration must be rejected")
				}
				var count int
				if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM deposit_orders`).Scan(&count); err != nil {
					t.Fatal(err)
				}
				if count != 0 {
					t.Fatalf("invalid order was persisted: count=%d", count)
				}
				return
			}
			if err != nil {
				t.Fatalf("boundary amount %d must be accepted: %v", tc.amount, err)
			}
		})
	}
}
