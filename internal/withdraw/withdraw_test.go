package withdraw

import (
	"context"
	"errors"
	"os"
	"testing"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5/pgxpool"
)

const withdrawDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=withdraw"
const withdrawLedgerDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=public_withdraw"

func setupWithdraw(t *testing.T) (*Store, *ledger.Store) {
	t.Helper()
	wp := mustPool(t, os.Getenv("TEST_WITHDRAW_DATABASE_URL"), withdrawDSN)
	lp := mustPool(t, os.Getenv("TEST_LEDGER_DATABASE_URL"), withdrawLedgerDSN)
	t.Cleanup(wp.Close)
	t.Cleanup(lp.Close)
	t.Cleanup(func() {
		_, _ = wp.Exec(context.Background(), "DROP SCHEMA IF EXISTS withdraw CASCADE")
		_, _ = lp.Exec(context.Background(), "DROP SCHEMA IF EXISTS public_withdraw CASCADE")
	})
	ctx := context.Background()

	if _, err := wp.Exec(ctx, "DROP SCHEMA IF EXISTS withdraw CASCADE; CREATE SCHEMA withdraw;"); err != nil {
		t.Fatalf("reset withdraw schema: %v", err)
	}
	runMigration(t, wp, "../../db/withdraw/migrations/001_init.sql")
	runMigration(t, wp, "../../db/withdraw/migrations/003_payee_display.sql")
	runMigration(t, wp, "../../db/withdraw/migrations/002_payout.sql")
	runMigration(t, wp, "../../db/withdraw/migrations/004_payee_verifications.sql")
	runMigration(t, wp, "../../db/withdraw/migrations/005_withdraw_methods.sql")

	if _, err := lp.Exec(ctx, "DROP SCHEMA IF EXISTS public_withdraw CASCADE; CREATE SCHEMA public_withdraw;"); err != nil {
		t.Fatalf("reset ledger schema: %v", err)
	}
	runMigration(t, lp, "../../db/ledger/migrations/001_init.sql")
	if _, err := lp.Exec(ctx, `INSERT INTO chart_of_accounts (subject, type, normal_side, description)
		VALUES ('BANK_SETTLEMENT', 'asset', 'D', '银行/托管结算户')`); err != nil {
		t.Fatalf("seed settlement account: %v", err)
	}
	if _, err := lp.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1','test','CNY')`); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}

	return NewStore(wp), ledger.NewStore(lp)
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

// seedWallet creates a user wallet with the given available balance.
func seedWallet(t *testing.T, lg *ledger.Store, tenantID, userID, currency string, available int64) int64 {
	t.Helper()
	id, err := lg.CreateAccount(context.Background(), tenantID, userID, currency)
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	if available > 0 {
		// credit available directly (test seed)
		transit, err := lg.EnsurePlatformAccount(context.Background(), tenantID, "CHANNEL_IN_TRANSIT", currency)
		if err != nil {
			t.Fatalf("transit account: %v", err)
		}
		if _, err := lg.Post(context.Background(), ledger.PostParams{
			TenantID: tenantID, JournalNo: "seed:" + userID, BizType: "adjust", BizRef: userID, Currency: currency,
			OperatorType: 1, OperatorID: "test",
			Entries: []ledger.Entry{
				{AccountID: transit, Bucket: 1, Direction: "D", Amount: available},
				{AccountID: id, Bucket: 1, Direction: "C", Amount: available},
			},
		}); err != nil {
			t.Fatalf("seed balance: %v", err)
		}
	}
	return id
}

func seedPayee(t *testing.T, s *Store, tenantID, userID string) string {
	t.Helper()
	id := "payee-1"
	if _, err := s.pool.Exec(context.Background(), `
		INSERT INTO payee_accounts (id, tenant_id, user_id, name_hash, account_no_hash, verified)
		VALUES ($1, $2, $3, $4, $5, true)`,
		id, tenantID, userID, []byte("alice"), []byte("acct-1")); err != nil {
		t.Fatalf("seed payee: %v", err)
	}
	return id
}

func TestCreateWithdrawalFreezes(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	payeeID := seedPayee(t, s, "t1", "u1")

	orderID, err := s.CreateWithdrawalOrder(ctx, lg, "t1", "u1", payeeID, "CNY", 1000, 0, "w-key-1")
	if err != nil {
		t.Fatalf("create withdrawal: %v", err)
	}
	if orderID == "" {
		t.Fatal("empty order id")
	}

	av, fr, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatalf("get balance: %v", err)
	}
	if av != 9000 || fr != 1000 {
		t.Fatalf("balance after freeze = available %d frozen %d, want 9000/1000", av, fr)
	}
}

func TestCreateWithdrawalIdempotent(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	payeeID := seedPayee(t, s, "t1", "u1")

	id1, err := s.CreateWithdrawalOrder(ctx, lg, "t1", "u1", payeeID, "CNY", 1000, 0, "w-key-1")
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	id2, err := s.CreateWithdrawalOrder(ctx, lg, "t1", "u1", payeeID, "CNY", 1000, 0, "w-key-1")
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if id1 != id2 {
		t.Fatalf("idempotent mismatch: %s vs %s", id1, id2)
	}
	_, fr, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatalf("get balance: %v", err)
	}
	if fr != 1000 {
		t.Fatalf("frozen = %d, want 1000 (not double-frozen)", fr)
	}
}

func TestCreateWithdrawalInsufficientBalance(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 500)
	payeeID := seedPayee(t, s, "t1", "u1")

	if _, err := s.CreateWithdrawalOrder(ctx, lg, "t1", "u1", payeeID, "CNY", 1000, 0, "w-key-1"); err == nil {
		t.Fatal("insufficient balance must be rejected")
	}
	av, fr, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatalf("get balance: %v", err)
	}
	if av != 500 || fr != 0 {
		t.Fatalf("balance after reject = %d/%d, want 500/0 (unchanged)", av, fr)
	}
	// WDR-002: 冻结失败 → 不创建单. The claim row must not survive.
	var orders int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM withdrawal_orders`).Scan(&orders); err != nil {
		t.Fatalf("count orders: %v", err)
	}
	if orders != 0 {
		t.Fatalf("orders = %d, want 0 (no claim left behind)", orders)
	}
}

// brokenLedgerStore points at a schema with no ledger tables, simulating the
// ledger database being unavailable while the withdraw schema stays healthy.
func brokenLedgerStore(t *testing.T) *ledger.Store {
	t.Helper()
	pool := mustPool(t, "", "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=withdraw_ledger_down")
	t.Cleanup(pool.Close)
	return ledger.NewStore(pool)
}

func TestCreateWithdrawalLedgerDownThenHeals(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	payeeID := seedPayee(t, s, "t1", "u1")

	// Ledger outage: creation fails without moving funds. The claim row may
	// remain, but no freeze committed — the retry below must resolve it.
	if _, err := s.CreateWithdrawalOrder(ctx, brokenLedgerStore(t), "t1", "u1", payeeID, "CNY", 1000, 0, "w-key-1"); err == nil {
		t.Fatal("create must fail while the ledger is down")
	}
	av, fr, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatalf("get balance: %v", err)
	}
	if av != 10000 || fr != 0 {
		t.Fatalf("balance during outage = %d/%d, want 10000/0", av, fr)
	}

	// Same key after recovery: resumes creation and freezes exactly once.
	orderID, err := s.CreateWithdrawalOrder(ctx, lg, "t1", "u1", payeeID, "CNY", 1000, 0, "w-key-1")
	if err != nil {
		t.Fatalf("create after recovery: %v", err)
	}
	av, fr, _, _, err = lg.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatalf("get balance after recovery: %v", err)
	}
	if av != 9000 || fr != 1000 {
		t.Fatalf("balance after recovery = %d/%d, want 9000/1000", av, fr)
	}
	var orders int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM withdrawal_orders WHERE idempotency_key = 'w-key-1'`).Scan(&orders); err != nil {
		t.Fatalf("count orders: %v", err)
	}
	if orders != 1 || orderID == "" {
		t.Fatalf("orders = %d (id %q), want exactly 1", orders, orderID)
	}
}

func TestCreateWithdrawalRejectsIdempotencyPayloadConflict(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	payeeID := seedPayee(t, s, "t1", "u1")
	if _, err := s.CreateWithdrawalOrder(ctx, lg, "t1", "u1", payeeID, "CNY", 1000, 0, "w-key-conflict"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		amount, fee int64
		currency    string
	}{
		{1001, 0, "CNY"},
		{1000, 1, "CNY"},
		{1000, 0, "USD"},
	} {
		if _, err := s.CreateWithdrawalOrder(ctx, lg, "t1", "u1", payeeID, tc.currency, tc.amount, tc.fee, "w-key-conflict"); !errors.Is(err, ErrIdempotencyConflict) {
			t.Fatalf("conflicting retry %+v error = %v", tc, err)
		}
	}
}

func TestApproveWithdrawalRevalidatesPayee(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	payeeID := seedPayee(t, s, "t1", "u1")
	orderID, err := s.CreateWithdrawalOrder(ctx, lg, "t1", "u1", payeeID, "CNY", 1000, 0, "approval-payee")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE payee_accounts SET verified=false WHERE id=$1`, payeeID); err != nil {
		t.Fatal(err)
	}
	if err := s.ApproveWithdrawal(ctx, "t1", orderID, "reviewer", nil); !errors.Is(err, ErrPayeeNotFound) {
		t.Fatalf("approval after payee revocation = %v, want ErrPayeeNotFound", err)
	}
}

func TestCreateWithdrawalHealsMissingFreeze(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	payeeID := seedPayee(t, s, "t1", "u1")

	// Simulate a crash after the claim insert but before the freeze.
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO withdrawal_orders (id, tenant_id, user_id, payee_id, amount_minor, fee_minor, currency, status, idempotency_key)
		VALUES ('ord-crash', 't1', 'u1', $1, 1000, 0, 'CNY', 1, 'w-key-crash')`, payeeID); err != nil {
		t.Fatalf("seed claim: %v", err)
	}

	orderID, err := s.CreateWithdrawalOrder(ctx, lg, "t1", "u1", payeeID, "CNY", 1000, 0, "w-key-crash")
	if err != nil {
		t.Fatalf("retry create: %v", err)
	}
	if orderID != "ord-crash" {
		t.Fatalf("order id = %q, want ord-crash (original claim)", orderID)
	}
	av, fr, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatalf("get balance: %v", err)
	}
	if av != 9000 || fr != 1000 {
		t.Fatalf("balance = %d/%d, want 9000/1000", av, fr)
	}

	// A further retry is a no-op returning the same order.
	again, err := s.CreateWithdrawalOrder(ctx, lg, "t1", "u1", payeeID, "CNY", 1000, 0, "w-key-crash")
	if err != nil {
		t.Fatalf("second retry: %v", err)
	}
	if again != "ord-crash" {
		t.Fatalf("second retry id = %q, want ord-crash", again)
	}
	_, fr, _, _, _ = lg.GetBalance(ctx, walletID)
	if fr != 1000 {
		t.Fatalf("frozen = %d, want 1000 (not double-frozen)", fr)
	}
}

func TestCreateWithdrawalConcurrentSameKey(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	payeeID := seedPayee(t, s, "t1", "u1")

	const workers = 2
	ids := make(chan string, workers)
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func() {
			id, err := s.CreateWithdrawalOrder(ctx, lg, "t1", "u1", payeeID, "CNY", 1000, 0, "w-key-race")
			ids <- id
			errs <- err
		}()
	}
	seen := map[string]bool{}
	for i := 0; i < workers; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent create: %v", err)
		}
		seen[<-ids] = true
	}
	if len(seen) != 1 {
		t.Fatalf("concurrent creates returned %d distinct ids, want 1", len(seen))
	}
	_, fr, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatalf("get balance: %v", err)
	}
	if fr != 1000 {
		t.Fatalf("frozen = %d, want 1000 (single freeze)", fr)
	}
	var orders int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM withdrawal_orders`).Scan(&orders); err != nil {
		t.Fatalf("count orders: %v", err)
	}
	if orders != 1 {
		t.Fatalf("orders = %d, want 1", orders)
	}
}

func TestRejectWithdrawalRefunds(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	payeeID := seedPayee(t, s, "t1", "u1")

	orderID, err := s.CreateWithdrawalOrder(ctx, lg, "t1", "u1", payeeID, "CNY", 1000, 0, "w-key-1")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := s.RejectWithdrawal(ctx, lg, "t1", orderID, "WDR_REJECTED", "test"); err != nil {
		t.Fatalf("reject: %v", err)
	}

	av, fr, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatalf("balance: %v", err)
	}
	if av != 10000 || fr != 0 {
		t.Fatalf("balance after refund = %d/%d, want 10000/0", av, fr)
	}
	var status int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM withdrawal_orders WHERE id = $1`, orderID).Scan(&status); err != nil {
		t.Fatalf("query status: %v", err)
	}
	if status != 8 {
		t.Fatalf("status = %d, want 8 (拒绝)", status)
	}
}

func TestRejectWithdrawalWrongStatus(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	payeeID := seedPayee(t, s, "t1", "u1")

	orderID, _ := s.CreateWithdrawalOrder(ctx, lg, "t1", "u1", payeeID, "CNY", 1000, 0, "w-key-1")
	if err := s.RejectWithdrawal(ctx, lg, "t1", orderID, "x", "y"); err != nil {
		t.Fatalf("first reject: %v", err)
	}
	// second reject must fail (status already 8)
	if err := s.RejectWithdrawal(ctx, lg, "t1", orderID, "x", "y"); err == nil {
		t.Fatal("second reject must fail")
	}
}

func TestFailWithdrawalRefunds(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	payeeID := seedPayee(t, s, "t1", "u1")

	orderID, err := s.CreateWithdrawalOrder(ctx, lg, "t1", "u1", payeeID, "CNY", 1000, 0, "w-key-1")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := s.FailWithdrawal(ctx, lg, "t1", orderID, "WDR_PAYOUT_FAILED", "channel down"); err != nil {
		t.Fatalf("fail: %v", err)
	}

	av, fr, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatalf("balance: %v", err)
	}
	if av != 10000 || fr != 0 {
		t.Fatalf("balance after fail-refund = %d/%d, want 10000/0", av, fr)
	}
	var status int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM withdrawal_orders WHERE id = $1`, orderID).Scan(&status); err != nil {
		t.Fatalf("query status: %v", err)
	}
	if status != 7 {
		t.Fatalf("status = %d, want 7 (已退回)", status)
	}
}
