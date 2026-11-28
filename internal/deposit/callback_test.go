package deposit

import (
	"context"
	"os"
	"testing"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5/pgxpool"
)

const depositDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=deposit"
const depositLedgerDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=public_deposit"

func setupDepositFull(t *testing.T) (*Store, *ledger.Store) {
	t.Helper()
	depositPool := mustPool(t, os.Getenv("TEST_DEPOSIT_DATABASE_URL"), depositDSN)
	ledgerPool := mustPool(t, os.Getenv("TEST_LEDGER_DATABASE_URL"), depositLedgerDSN)

	ctx := context.Background()
	// deposit schema
	if _, err := depositPool.Exec(ctx, "DROP SCHEMA IF EXISTS deposit CASCADE; CREATE SCHEMA deposit;"); err != nil {
		t.Fatalf("reset deposit schema: %v", err)
	}
	runMigration(t, depositPool, "../../db/deposit/migrations/001_init.sql")
	if _, err := depositPool.Exec(ctx, `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
		VALUES ('ch1', 't1', 'bank_cn_01', 'bank', 'CNY', 1, 1000000)`); err != nil {
		t.Fatalf("seed channel: %v", err)
	}

	// ledger schema (public_deposit to avoid clashing with internal/ledger)
	if _, err := ledgerPool.Exec(ctx, "DROP SCHEMA IF EXISTS public_deposit CASCADE; CREATE SCHEMA public_deposit;"); err != nil {
		t.Fatalf("reset ledger schema: %v", err)
	}
	runMigration(t, ledgerPool, "../../db/ledger/migrations/001_init.sql")
	if _, err := ledgerPool.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1','test','CNY')`); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}

	t.Cleanup(func() {
		depositPool.Close()
		ledgerPool.Close()
	})
	return NewStore(depositPool), ledger.NewStore(ledgerPool)
}

func mustPool(t *testing.T, env, fallback string) *pgxpool.Pool {
	t.Helper()
	dsn := env
	if dsn == "" {
		dsn = fallback
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		pool.Close()
		t.Skipf("postgres unreachable: %v", err)
	}
	return pool
}

func runMigration(t *testing.T, pool *pgxpool.Pool, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read migration %s: %v", path, err)
	}
	if _, err := pool.Exec(context.Background(), string(b)); err != nil {
		t.Fatalf("apply migration %s: %v", path, err)
	}
}

func TestProcessCallbackCredits(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()

	orderID, err := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "key-1")
	if err != nil {
		t.Fatalf("create order: %v", err)
	}

	if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-1", orderID, "paid", 1000); err != nil {
		t.Fatalf("process callback: %v", err)
	}

	var status int16
	var credited int64
	if err := s.pool.QueryRow(ctx, `SELECT status, credited_minor FROM deposit_orders WHERE id = $1`, orderID).Scan(&status, &credited); err != nil {
		t.Fatalf("query order: %v", err)
	}
	if status != 4 {
		t.Fatalf("order status = %d, want 4 (已入账)", status)
	}
	if credited != 1000 {
		t.Fatalf("credited = %d, want 1000 (fee=0)", credited)
	}

	walletID, err := lg.CreateAccount(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatalf("wallet: %v", err)
	}
	av, _, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatalf("balance: %v", err)
	}
	if av != 1000 {
		t.Fatalf("wallet available = %d, want 1000", av)
	}
}

func TestProcessCallbackIdempotent(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()

	orderID, _ := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "key-1")
	if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-1", orderID, "paid", 1000); err != nil {
		t.Fatalf("first callback: %v", err)
	}
	// duplicate callback must not credit again
	if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-1", orderID, "paid", 1000); err != nil {
		t.Fatalf("second callback: %v", err)
	}

	var credited int64
	if err := s.pool.QueryRow(ctx, `SELECT credited_minor FROM deposit_orders WHERE id = $1`, orderID).Scan(&credited); err != nil {
		t.Fatalf("query order: %v", err)
	}
	if credited != 1000 {
		t.Fatalf("credited = %d, want 1000 (not double-credited)", credited)
	}

	var callbacks int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM payment_callbacks WHERE channel_order_id = 'ch-order-1'`).Scan(&callbacks); err != nil {
		t.Fatalf("count callbacks: %v", err)
	}
	if callbacks != 1 {
		t.Fatalf("callbacks = %d, want 1 (idempotent)", callbacks)
	}
}

func TestProcessCallbackAmountMismatch(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()

	orderID, _ := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "key-1")
	if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-1", orderID, "paid", 999); err == nil {
		t.Fatal("amount mismatch must be rejected")
	}

	var status int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id = $1`, orderID).Scan(&status); err != nil {
		t.Fatalf("query order: %v", err)
	}
	if status != 1 {
		t.Fatalf("order status = %d, want 1 (still 待支付)", status)
	}
}
