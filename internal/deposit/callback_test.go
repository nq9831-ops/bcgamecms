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

// Shared with internal/recon because both test packages reset the deposit schema.
const depositSchemaLockID int64 = 1410065407

func setupDepositFull(t *testing.T) (*Store, *ledger.Store) {
	t.Helper()
	depositPool := mustPool(t, os.Getenv("TEST_DEPOSIT_DATABASE_URL"), depositDSN)
	ledgerPool := mustPool(t, os.Getenv("TEST_LEDGER_DATABASE_URL"), depositLedgerDSN)
	t.Cleanup(func() {
		depositPool.Close()
		ledgerPool.Close()
	})
	unlock := lockDepositSchema(t, depositPool)

	ctx := context.Background()
	// deposit schema
	if _, err := depositPool.Exec(ctx, "DROP SCHEMA IF EXISTS deposit CASCADE; CREATE SCHEMA deposit;"); err != nil {
		t.Fatalf("reset deposit schema: %v", err)
	}
	for _, name := range []string{"001_init.sql", "002_diffs.sql"} {
		runMigration(t, depositPool, "../../db/deposit/migrations/"+name)
	}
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

	t.Cleanup(unlock)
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
		t.Fatalf("postgres unavailable: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		pool.Close()
		t.Fatalf("postgres unreachable: %v", err)
	}
	return pool
}

func lockDepositSchema(t *testing.T, pool *pgxpool.Pool) func() {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin schema lock: %v", err)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, depositSchemaLockID); err != nil {
		tx.Rollback(ctx)
		t.Fatalf("lock shared deposit test schema: %v", err)
	}
	return func() {
		if err := tx.Rollback(ctx); err != nil {
			t.Errorf("release deposit test schema lock: %v", err)
		}
	}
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

func TestProcessCallbackAmountMismatchParksOrder(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()

	orderID, _ := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "key-1")
	if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-1", orderID, "paid", 999); err == nil {
		t.Fatal("amount mismatch must be rejected")
	}

	// DEP-021: 金额不符整单挂账 (status 7), 差额不入账.
	var status int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id = $1`, orderID).Scan(&status); err != nil {
		t.Fatalf("query order: %v", err)
	}
	if status != 7 {
		t.Fatalf("order status = %d, want 7 (挂账)", status)
	}
	var verify, process int16
	if err := s.pool.QueryRow(ctx, `
		SELECT verify_status, process_status FROM payment_callbacks WHERE channel_order_id = 'ch-order-1'`).
		Scan(&verify, &process); err != nil {
		t.Fatalf("query callback: %v", err)
	}
	if verify != 2 || process != 2 {
		t.Fatalf("callback verify/process = %d/%d, want 2/2 (校验失败/挂账)", verify, process)
	}

	// A redelivered mismatched callback stays parked and keeps failing loudly.
	if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-1", orderID, "paid", 999); err == nil {
		t.Fatal("repeated mismatch must keep failing")
	}
	var callbacks int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM payment_callbacks`).Scan(&callbacks); err != nil {
		t.Fatalf("count callbacks: %v", err)
	}
	if callbacks != 1 {
		t.Fatalf("callbacks = %d, want 1 (idempotent claim)", callbacks)
	}
}

// brokenLedger returns a ledger store whose schema is missing, simulating the
// ledger database being unavailable while the deposit schema stays healthy.
func brokenLedger(t *testing.T) *ledger.Store {
	t.Helper()
	pool := mustPool(t, "", "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=ledger_down")
	t.Cleanup(pool.Close)
	return ledger.NewStore(pool)
}

func TestProcessCallbackLedgerFailureThenRetry(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()

	orderID, err := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "key-1")
	if err != nil {
		t.Fatalf("create order: %v", err)
	}

	// Ledger outage: the callback must fail and leave the order at 3 (已支付
	// 未入账) instead of silently marking it credited.
	if err := s.ProcessCallback(ctx, brokenLedger(t), "t1", "ch1", "ch-order-1", orderID, "paid", 1000); err == nil {
		t.Fatal("callback must fail while the ledger is down")
	}
	var status int16
	var credited *int64
	if err := s.pool.QueryRow(ctx, `SELECT status, credited_minor FROM deposit_orders WHERE id = $1`, orderID).Scan(&status, &credited); err != nil {
		t.Fatalf("query order: %v", err)
	}
	if status != 3 {
		t.Fatalf("status = %d, want 3 (已支付，可重试)", status)
	}
	if credited != nil {
		t.Fatalf("credited_minor = %v, want NULL", *credited)
	}

	// Channel redelivers the same callback once the ledger is back: it must
	// resume the credit rather than being treated as a duplicate no-op.
	if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-1", orderID, "paid", 1000); err != nil {
		t.Fatalf("retry callback: %v", err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT status, credited_minor FROM deposit_orders WHERE id = $1`, orderID).Scan(&status, &credited); err != nil {
		t.Fatalf("query order after retry: %v", err)
	}
	if status != 4 || credited == nil || *credited != 1000 {
		t.Fatalf("after retry status/credited = %d/%v, want 4/1000", status, credited)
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
		t.Fatalf("available = %d, want 1000 (credited exactly once)", av)
	}

	// A further redelivery after credit is a no-op success.
	if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-1", orderID, "paid", 1000); err != nil {
		t.Fatalf("post-credit duplicate: %v", err)
	}
	av, _, _, _, _ = lg.GetBalance(ctx, walletID)
	if av != 1000 {
		t.Fatalf("available after duplicate = %d, want 1000 (no double credit)", av)
	}
}

func TestRetryUncreditedSweeps(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()

	order1, _ := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "key-1")
	order2, _ := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 2000, "key-2")
	down := brokenLedger(t)
	if err := s.ProcessCallback(ctx, down, "t1", "ch1", "ch-order-1", order1, "paid", 1000); err == nil {
		t.Fatal("callback 1 must fail while ledger is down")
	}
	if err := s.ProcessCallback(ctx, down, "t1", "ch1", "ch-order-2", order2, "paid", 2000); err == nil {
		t.Fatal("callback 2 must fail while ledger is down")
	}

	scanned, credited, lastErr := s.RetryUncredited(ctx, lg, 10)
	if scanned != 2 || credited != 2 || lastErr != nil {
		t.Fatalf("retry = scanned %d credited %d err %v, want 2/2/nil", scanned, credited, lastErr)
	}

	walletID, _ := lg.CreateAccount(ctx, "t1", "u1", "CNY")
	av, _, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatalf("balance: %v", err)
	}
	if av != 3000 {
		t.Fatalf("available = %d, want 3000", av)
	}

	var status int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id = $1`, order1).Scan(&status); err != nil {
		t.Fatalf("query order: %v", err)
	}
	if status != 4 {
		t.Fatalf("order status = %d, want 4", status)
	}

	// Nothing left to sweep.
	scanned, credited, lastErr = s.RetryUncredited(ctx, lg, 10)
	if scanned != 0 || credited != 0 || lastErr != nil {
		t.Fatalf("second sweep = %d/%d/%v, want 0/0/nil", scanned, credited, lastErr)
	}
}

func TestProcessCallbackClosedOrderParks(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()

	orderID, _ := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "key-1")
	if _, err := s.pool.Exec(ctx, `UPDATE deposit_orders SET status = 6 WHERE id = $1`, orderID); err != nil {
		t.Fatalf("close order: %v", err)
	}
	if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-1", orderID, "paid", 1000); err == nil {
		t.Fatal("late callback on a closed order must be reported")
	}
	var status int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id = $1`, orderID).Scan(&status); err != nil {
		t.Fatalf("query order: %v", err)
	}
	if status != 7 {
		t.Fatalf("status = %d, want 7 (关单后回调 → 挂账)", status)
	}

	// 状态不符也必须落差异池，供人工复核 (12 DEP-015).
	var typ int16
	var platform, channel int64
	if err := s.pool.QueryRow(ctx, `
		SELECT type, platform_minor, channel_minor FROM deposit_diffs WHERE order_id = $1`,
		orderID).Scan(&typ, &platform, &channel); err != nil {
		t.Fatalf("query diff: %v", err)
	}
	if typ != DiffTypeStatusMismatch || platform != 1000 || channel != 1000 {
		t.Fatalf("diff = %d/%d/%d, want 3/1000/1000 (状态不符)", typ, platform, channel)
	}
}

func TestAmountMismatchRecordsDiff(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()
	orderID, _ := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "key-1")
	_ = s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-1", orderID, "paid", 999)
	_ = s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-1", orderID, "paid", 999) // redelivery
	var typ, status int16
	var platform, channel, diff int64
	if err := s.pool.QueryRow(ctx, `SELECT type, status, platform_minor, channel_minor, diff_minor FROM deposit_diffs WHERE order_id = $1`, orderID).
		Scan(&typ, &status, &platform, &channel, &diff); err != nil {
		t.Fatalf("query diff: %v", err)
	}
	if typ != 1 || status != 1 || platform != 1000 || channel != 999 || diff != 1 {
		t.Fatalf("diff = %d/%d/%d/%d/%d, want 1/1/1000/999/1", typ, status, platform, channel, diff)
	}
	var n int
	_ = s.pool.QueryRow(ctx, `SELECT count(*) FROM deposit_diffs`).Scan(&n)
	if n != 1 {
		t.Fatalf("diffs = %d, want 1", n)
	}
}

func TestUnknownOrderRecordsOverpaymentDiff(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()
	if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-x", "missing-order", "paid", 500); err == nil {
		t.Fatal("unknown order must error")
	}
	var typ int16
	var diff int64
	var orderless bool
	if err := s.pool.QueryRow(ctx, `
		SELECT type, diff_minor, order_id IS NULL
		FROM deposit_diffs WHERE channel_order_id = 'ch-order-x'`).Scan(&typ, &diff, &orderless); err != nil {
		t.Fatalf("query diff: %v", err)
	}
	if typ != 2 || diff != -500 || !orderless {
		t.Fatalf("diff = type:%d diff_minor:%d orderless:%t, want 2/-500/true (长款)", typ, diff, orderless)
	}
}
