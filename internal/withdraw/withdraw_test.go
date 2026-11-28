package withdraw

import (
	"context"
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
	ctx := context.Background()

	if _, err := wp.Exec(ctx, "DROP SCHEMA IF EXISTS withdraw CASCADE; CREATE SCHEMA withdraw;"); err != nil {
		t.Fatalf("reset withdraw schema: %v", err)
	}
	runMigration(t, wp, "../../db/withdraw/migrations/001_init.sql")

	if _, err := lp.Exec(ctx, "DROP SCHEMA IF EXISTS public_withdraw CASCADE; CREATE SCHEMA public_withdraw;"); err != nil {
		t.Fatalf("reset ledger schema: %v", err)
	}
	runMigration(t, lp, "../../db/ledger/migrations/001_init.sql")
	if _, err := lp.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1','test','CNY')`); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}

	t.Cleanup(func() { wp.Close(); lp.Close() })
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
