package ledger

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

const accountDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"

func setupAccount(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = accountDSN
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
	if _, err := pool.Exec(ctx, "DROP SCHEMA public CASCADE; CREATE SCHEMA public;"); err != nil {
		pool.Close()
		t.Fatalf("reset schema: %v", err)
	}
	migration, err := os.ReadFile("../../db/ledger/migrations/001_init.sql")
	if err != nil {
		pool.Close()
		t.Fatalf("read migration: %v", err)
	}
	if _, err := pool.Exec(ctx, string(migration)); err != nil {
		pool.Close()
		t.Fatalf("apply migration: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1','test','CNY')`); err != nil {
		pool.Close()
		t.Fatalf("seed tenant: %v", err)
	}
	t.Cleanup(pool.Close)
	return NewStore(pool)
}

func TestNewStore(t *testing.T) {
	s := setupAccount(t)
	if s == nil {
		t.Fatal("NewStore returned nil")
	}
	if s.pool == nil {
		t.Fatal("NewStore returned a Store with a nil pool")
	}
}

func TestCreateAccountIdempotent(t *testing.T) {
	s := setupAccount(t)
	ctx := context.Background()

	id1, err := s.CreateAccount(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatalf("first CreateAccount: %v", err)
	}
	id2, err := s.CreateAccount(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatalf("second CreateAccount: %v", err)
	}
	if id1 != id2 {
		t.Fatalf("CreateAccount not idempotent: %d vs %d", id1, id2)
	}
}

func TestCreateAccountInitializesZeroBalance(t *testing.T) {
	s := setupAccount(t)
	ctx := context.Background()

	id, err := s.CreateAccount(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	av, fr, pe, bo, err := s.GetBalance(ctx, id)
	if err != nil {
		t.Fatalf("GetBalance: %v", err)
	}
	if av != 0 || fr != 0 || pe != 0 || bo != 0 {
		t.Fatalf("initial balance = %d/%d/%d/%d, want all zero", av, fr, pe, bo)
	}
}

func TestJournalExists(t *testing.T) {
	s := setupAccount(t)
	ctx := context.Background()

	exists, err := s.JournalExists(ctx, "j-1")
	if err != nil {
		t.Fatalf("JournalExists: %v", err)
	}
	if exists {
		t.Fatal("journal must not exist before posting")
	}

	walletID, err := s.CreateAccount(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	transitID, err := s.EnsurePlatformAccount(ctx, "t1", "CHANNEL_IN_TRANSIT", "CNY")
	if err != nil {
		t.Fatalf("EnsurePlatformAccount: %v", err)
	}
	if _, err := s.Post(ctx, PostParams{
		TenantID: "t1", JournalNo: "j-1", BizType: "adjust", BizRef: "j-1", Currency: "CNY",
		OperatorType: 1, OperatorID: "test",
		Entries: []Entry{
			{AccountID: transitID, Bucket: 1, Direction: "D", Amount: 100},
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: 100},
		},
	}); err != nil {
		t.Fatalf("Post: %v", err)
	}

	exists, err = s.JournalExists(ctx, "j-1")
	if err != nil {
		t.Fatalf("JournalExists after post: %v", err)
	}
	if !exists {
		t.Fatal("journal must exist after a committed post")
	}
}

func TestGetBalanceMissingAccount(t *testing.T) {
	s := setupAccount(t)
	ctx := context.Background()

	if _, _, _, _, err := s.GetBalance(ctx, 999999); err == nil {
		t.Fatal("GetBalance on missing account must fail")
	}
}
