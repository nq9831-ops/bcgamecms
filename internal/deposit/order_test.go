package deposit

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

const orderDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=deposit"

func setupDeposit(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("TEST_DEPOSIT_DATABASE_URL")
	if dsn == "" {
		dsn = orderDSN
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	ctx := context.Background()
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Skipf("postgres unreachable: %v", err)
	}
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS deposit CASCADE; CREATE SCHEMA deposit;"); err != nil {
		pool.Close()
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
		pool.Close()
		t.Fatalf("seed channel: %v", err)
	}
	t.Cleanup(pool.Close)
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
