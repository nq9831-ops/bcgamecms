package deposit

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5/pgconn"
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
	for _, name := range []string{"001_init.sql", "002_diffs.sql", "003_channel_metadata.sql", "004_refunds.sql"} {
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

func resolveTestDatabaseURL(t *testing.T, fallback string) string {
	t.Helper()
	base := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if base == "" {
		return fallback
	}
	baseURL, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse TEST_DATABASE_URL: %v", err)
	}
	fallbackURL, err := url.Parse(fallback)
	if err != nil {
		t.Fatalf("parse fallback database URL: %v", err)
	}
	query := baseURL.Query()
	query.Set("search_path", fallbackURL.Query().Get("search_path"))
	baseURL.RawQuery = query.Encode()
	return baseURL.String()
}

func mustPool(t *testing.T, env, fallback string) *pgxpool.Pool {
	t.Helper()
	dsn := env
	if dsn == "" {
		dsn = resolveTestDatabaseURL(t, fallback)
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

func TestProcessCallbackRefundReversesCreditOnce(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()
	orderID, err := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "refund-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-refund-1", orderID, "paid", 1000); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-refund-1", orderID, "refunded", 1000); err != nil {
			t.Fatalf("refund attempt %d: %v", i, err)
		}
	}
	var status int16
	var refunded int64
	if err := s.pool.QueryRow(ctx, `SELECT status, refunded_minor FROM deposit_orders WHERE id=$1`, orderID).Scan(&status, &refunded); err != nil {
		t.Fatal(err)
	}
	if status != 8 || refunded != 1000 {
		t.Fatalf("refunded order status=%d refunded_minor=%d, want 8/1000", status, refunded)
	}
	walletID, err := lg.CreateAccount(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	available, _, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil || available != 0 {
		t.Fatalf("balance after refund=%d, err=%v, want 0", available, err)
	}
}

func TestProcessCallbackRefundReversesPostedCreditWhenOrderStillPaid(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()
	hooked := NewStoreWithHooks(s.pool, Hooks{Credited: func(context.Context, string, string, string, string, int64) error {
		return errors.New("hook unavailable")
	}})
	orderID, err := hooked.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "refund-posted-paid")
	if err != nil {
		t.Fatal(err)
	}
	if err := hooked.ProcessCallback(ctx, lg, "t1", "ch1", "ch-refund-posted", orderID, "paid", 1000); err == nil {
		t.Fatal("expected credited hook failure")
	}
	var status int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id=$1`, orderID).Scan(&status); err != nil || status != 3 {
		t.Fatalf("order after hook failure status=%d err=%v, want 3", status, err)
	}
	if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-refund-posted", orderID, "refunded", 1000); err != nil {
		t.Fatal(err)
	}
	walletID, err := lg.CreateAccount(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	available, _, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil || available != 0 {
		t.Fatalf("balance after posted-credit refund=%d err=%v, want 0", available, err)
	}
	var refunded int64
	if err := s.pool.QueryRow(ctx, `SELECT status, refunded_minor FROM deposit_orders WHERE id=$1`, orderID).Scan(&status, &refunded); err != nil || status != 8 || refunded != 1000 {
		t.Fatalf("refunded order status=%d refunded=%d err=%v", status, refunded, err)
	}
}

func TestProcessCallbackRefundUsesNetCreditWhenOrderStillPaid(t *testing.T) {
	for _, recorded := range []bool{true, false} {
		name := "credited marker pending"
		if recorded {
			name = "credited amount recorded"
		}
		t.Run(name, func(t *testing.T) {
			s, lg := setupDepositFull(t)
			ctx := context.Background()
			store := s
			if !recorded {
				store = NewStoreWithHooks(s.pool, Hooks{Credited: func(context.Context, string, string, string, string, int64) error {
					return errors.New("hook unavailable")
				}})
			}
			orderID, err := store.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "refund-net-credit")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.pool.Exec(ctx, `UPDATE deposit_orders SET fee_minor=100 WHERE id=$1`, orderID); err != nil {
				t.Fatal(err)
			}
			err = store.ProcessCallback(ctx, lg, "t1", "ch1", "ch-refund-net", orderID, "paid", 1000)
			if recorded && err != nil {
				t.Fatal(err)
			}
			if !recorded && err == nil {
				t.Fatal("expected hook failure with ledger credit committed")
			}
			if recorded {
				if _, err := s.pool.Exec(ctx, `UPDATE deposit_orders SET status=3 WHERE id=$1`, orderID); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-refund-net", orderID, "refunded", 1000); err != nil {
				t.Fatalf("refund net credit: %v", err)
			}
			var status int16
			var refunded int64
			if err := s.pool.QueryRow(ctx, `SELECT status, refunded_minor FROM deposit_orders WHERE id=$1`, orderID).Scan(&status, &refunded); err != nil {
				t.Fatal(err)
			}
			if status != 8 || refunded != 900 {
				t.Fatalf("refunded order status=%d refunded_minor=%d, want 8/900", status, refunded)
			}
			walletID, err := lg.CreateAccount(ctx, "t1", "u1", "CNY")
			if err != nil {
				t.Fatal(err)
			}
			available, _, _, _, err := lg.GetBalance(ctx, walletID)
			if err != nil || available != 0 {
				t.Fatalf("wallet after refund=%d, err=%v, want 0", available, err)
			}
		})
	}
}

func TestProcessCallbackRefundWaitsForConcurrentCredit(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()
	hookEntered := make(chan struct{})
	releaseHook := make(chan struct{})
	hooked := NewStoreWithHooks(s.pool, Hooks{Credited: func(context.Context, string, string, string, string, int64) error {
		close(hookEntered)
		<-releaseHook
		return nil
	}})
	orderID, err := hooked.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "refund-credit-race")
	if err != nil {
		t.Fatal(err)
	}
	paidResult := make(chan error, 1)
	go func() {
		paidResult <- hooked.ProcessCallback(ctx, lg, "t1", "ch1", "ch-race", orderID, "paid", 1000)
	}()
	<-hookEntered
	refundResult := make(chan error, 1)
	go func() {
		refundResult <- s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-race", orderID, "refunded", 1000)
	}()
	close(releaseHook)
	if err := <-paidResult; err != nil {
		t.Fatal(err)
	}
	if err := <-refundResult; err != nil {
		t.Fatal(err)
	}
	walletID, err := lg.CreateAccount(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	available, _, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil || available != 0 {
		t.Fatalf("balance after concurrent credit/refund=%d err=%v, want 0", available, err)
	}
}

func TestProcessCallbackFailedMarksOnlyUnpaidOrder(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()
	orderID, err := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "failed-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-failed-1", orderID, "failed", 1000); err != nil {
		t.Fatal(err)
	}
	var status int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id=$1`, orderID).Scan(&status); err != nil || status != 5 {
		t.Fatalf("failed order status=%d err=%v, want 5", status, err)
	}
	if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-paid-1", orderID, "paid", 1000); err == nil {
		t.Fatal("paid callback on failed order must be parked")
	}
}

func TestProcessCallbackRefundWithoutFundsParksForReview(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()
	orderID, err := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "refund-empty")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-paid-empty", orderID, "paid", 1000); err != nil {
		t.Fatal(err)
	}
	walletID, err := lg.CreateAccount(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	transitID, err := lg.EnsurePlatformAccount(ctx, "t1", "CHANNEL_IN_TRANSIT", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lg.Post(ctx, ledger.PostParams{
		TenantID: "t1", JournalNo: "spend:refund-empty", BizType: "adjust", BizRef: orderID, Currency: "CNY",
		OperatorType: 1, OperatorID: "test",
		Entries: []ledger.Entry{
			{AccountID: walletID, Bucket: 1, Direction: "D", Amount: 1000},
			{AccountID: transitID, Bucket: 1, Direction: "C", Amount: 1000},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-refund-empty", orderID, "refunded", 1000); err == nil {
		t.Fatal("unfunded refund must be parked")
	}
	var status int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id=$1`, orderID).Scan(&status); err != nil || status != 7 {
		t.Fatalf("unfunded refund status=%d err=%v, want 7", status, err)
	}
	var diffs int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM deposit_diffs WHERE order_id=$1 AND type=3`, orderID).Scan(&diffs); err != nil || diffs != 1 {
		t.Fatalf("refund diff count=%d err=%v, want 1", diffs, err)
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
	} else {
		if !errors.Is(err, ErrCallbackAmountMismatch) {
			t.Fatalf("amount mismatch error = %v, want ErrCallbackAmountMismatch", err)
		}
		if err.Error() != "deposit: amount mismatch" {
			t.Fatalf("amount mismatch error = %q, want deposit: amount mismatch", err)
		}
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
	} else {
		if !errors.Is(err, ErrCallbackOrderNotFound) {
			t.Fatalf("unknown order error = %v, want ErrCallbackOrderNotFound", err)
		}
		if err.Error() != "deposit: order not found" {
			t.Fatalf("unknown order error = %q, want deposit: order not found", err)
		}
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

func TestProcessCallbackRecordDiffFailureWrapsSentinelAndCause(t *testing.T) {
	for _, tc := range []struct {
		name       string
		orderID    string
		amount     int64
		sentinel   error
		wantPrefix string
	}{
		{name: "order not found", orderID: "missing-order", amount: 500, sentinel: ErrCallbackOrderNotFound, wantPrefix: "deposit: order not found, record diff: deposit: record recon overpayment: "},
		{name: "amount mismatch", orderID: "order-1", amount: 999, sentinel: ErrCallbackAmountMismatch, wantPrefix: "deposit: amount mismatch, record diff: deposit: record diff: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, lg := setupDepositFull(t)
			ctx := context.Background()
			if tc.orderID == "order-1" {
				var err error
				tc.orderID, err = s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "key-1")
				if err != nil {
					t.Fatalf("create order: %v", err)
				}
			}
			if _, err := s.pool.Exec(ctx, `
				CREATE FUNCTION reject_callback_diff() RETURNS trigger LANGUAGE plpgsql AS $$
				BEGIN RAISE EXCEPTION 'injected callback diff failure'; END; $$;
				CREATE TRIGGER reject_callback_diff BEFORE INSERT ON deposit_diffs
				FOR EACH ROW EXECUTE FUNCTION reject_callback_diff();`); err != nil {
				t.Fatalf("install diff failure: %v", err)
			}

			err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-diff-failure", tc.orderID, "paid", tc.amount)
			if !errors.Is(err, tc.sentinel) {
				t.Fatalf("callback error = %v, want sentinel %v", err, tc.sentinel)
			}
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) {
				t.Fatalf("callback error = %v, want wrapped PostgreSQL cause", err)
			}
			if want := tc.wantPrefix + pgErr.Error(); err.Error() != want {
				t.Fatalf("callback error = %q, want %q", err, want)
			}
			if tc.name == "amount mismatch" {
				var status int16
				if err := s.pool.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id = $1`, tc.orderID).Scan(&status); err != nil {
					t.Fatal(err)
				}
				if status != 7 {
					t.Fatalf("order status = %d, want 7 (挂账)", status)
				}
				var verify, process int16
				if err := s.pool.QueryRow(ctx, `SELECT verify_status, process_status FROM payment_callbacks WHERE channel_order_id = 'ch-order-diff-failure'`).Scan(&verify, &process); err != nil {
					t.Fatal(err)
				}
				if verify != 2 || process != 2 {
					t.Fatalf("callback verify/process = %d/%d, want 2/2", verify, process)
				}
			}
		})
	}
}

func TestProcessCallbackChannelLoadFailureWrapsSentinelAndCause(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `ALTER TABLE payment_channels RENAME TO payment_channels_unavailable`); err != nil {
		t.Fatalf("hide payment channels: %v", err)
	}

	err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-channel-failure", "missing-order", "paid", 500)
	if !errors.Is(err, ErrCallbackOrderNotFound) {
		t.Fatalf("callback error = %v, want ErrCallbackOrderNotFound", err)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf("callback error = %v, want wrapped PostgreSQL cause", err)
	}
	if want := "deposit: order not found, load channel currency: " + pgErr.Error(); err.Error() != want {
		t.Fatalf("callback error = %q, want %q", err, want)
	}
}

func recordReconOverpayment(t *testing.T, s *Store, in Overpayment) int64 {
	t.Helper()
	ctx := context.Background()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin recon overpayment: %v", err)
	}
	defer tx.Rollback(ctx)
	id, err := s.RecordOverpaymentInTx(ctx, tx, in)
	if err != nil {
		t.Fatalf("RecordOverpaymentInTx: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit recon overpayment: %v", err)
	}
	return id
}

func TestProcessCallbackRejectsReconOverpaymentConflict(t *testing.T) {
	for _, tc := range []struct {
		name           string
		currency       string
		callbackAmount int64
		close          bool
		wantDetail     string
	}{
		{name: "amount changed", currency: "CNY", callbackAmount: 501, wantDetail: "amount or currency differs"},
		{name: "currency changed", currency: "USD", callbackAmount: 500, wantDetail: "amount or currency differs"},
		{name: "diff closed", currency: "CNY", callbackAmount: 500, close: true, wantDetail: "diff is not open (status 3)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, lg := setupDepositFull(t)
			ctx := context.Background()
			id := recordReconOverpayment(t, s, Overpayment{
				TenantID: "t1", ChannelID: "ch1", ChannelOrderID: "ch-recon-first",
				Currency: tc.currency, AmountMinor: 500,
			})
			if tc.close {
				tx, err := s.pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin diff closure: %v", err)
				}
				defer tx.Rollback(ctx)
				if err := s.CloseDiffInTx(ctx, tx, "t1", id, DiffClosure{
					OperatorID: "op1", Resolution: "channel confirmed",
				}); err != nil {
					t.Fatalf("close recon overpayment: %v", err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit diff closure: %v", err)
				}
			}
			before, err := s.ListDiffs(ctx, "t1", 0, 10)
			if err != nil || len(before) != 1 {
				t.Fatalf("diffs before callback = %+v, %v; want one recon overpayment", before, err)
			}

			err = s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-recon-first", "missing-order", "paid", tc.callbackAmount)
			if err == nil || !strings.Contains(err.Error(), "recon overpayment conflict") || !strings.Contains(err.Error(), tc.wantDetail) {
				t.Fatalf("ProcessCallback error = %v, want recon overpayment conflict containing %q", err, tc.wantDetail)
			}
			after, err := s.ListDiffs(ctx, "t1", 0, 10)
			if err != nil {
				t.Fatalf("list diffs after callback: %v", err)
			}
			if !reflect.DeepEqual(before, after) {
				t.Fatalf("callback modified existing recon overpayment:\nbefore = %+v\nafter  = %+v", before, after)
			}
		})
	}
}

func TestProcessCallbackReusesOpenReconOverpayment(t *testing.T) {
	for _, status := range []int16{DiffStatusPending, DiffStatusRequested} {
		t.Run(fmt.Sprintf("status_%d", status), func(t *testing.T) {
			s, lg := setupDepositFull(t)
			ctx := context.Background()
			id := recordReconOverpayment(t, s, Overpayment{
				TenantID: "t1", ChannelID: "ch1", ChannelOrderID: "ch-open-recon-first",
				Currency: "CNY", AmountMinor: 500,
			})
			if status == DiffStatusRequested {
				if err := s.RequestManualCredit(ctx, "t1", id, "op1", "verify channel receipt"); err != nil {
					t.Fatalf("request recon overpayment review: %v", err)
				}
			}
			before, err := s.ListDiffs(ctx, "t1", 0, 10)
			if err != nil || len(before) != 1 {
				t.Fatalf("diffs before callback = %+v, %v; want one recon overpayment", before, err)
			}

			for attempt := 1; attempt <= 2; attempt++ {
				err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-open-recon-first", "missing-order", "paid", 500)
				if err == nil || err.Error() != "deposit: order not found" {
					t.Fatalf("callback attempt %d error = %v, want deposit: order not found", attempt, err)
				}
			}
			after, err := s.ListDiffs(ctx, "t1", 0, 10)
			if err != nil {
				t.Fatalf("list diffs after callbacks: %v", err)
			}
			if !reflect.DeepEqual(before, after) {
				t.Fatalf("callbacks modified reused recon overpayment:\nbefore = %+v\nafter  = %+v", before, after)
			}
		})
	}
}
