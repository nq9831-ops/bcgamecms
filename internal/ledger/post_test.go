package ledger

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

const defaultDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"

// setup connects to a real PostgreSQL instance, applies the ledger migration
// and seeds one tenant plus the accounts each test needs. It skips when the
// database is unreachable so the suite never fakes an integration pass.
func setup(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = defaultDSN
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
	if _, err := pool.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1','test','CNY'),('t2','other','CNY')`); err != nil {
		pool.Close()
		t.Fatalf("seed tenants: %v", err)
	}
	t.Cleanup(pool.Close)
	return &Store{pool: pool}
}

// seedUserAccount creates a user wallet account with an initial available balance.
func seedUserAccount(t *testing.T, s *Store, tenant, userID, currency string) int64 {
	t.Helper()
	var id int64
	err := s.pool.QueryRow(context.Background(), `
		INSERT INTO ledger_accounts (tenant_id, owner_type, user_id, currency, kind, subject, normal_side)
		VALUES ($1, 1, $2, $3, 1, 'USER_WALLET', 'C') RETURNING id`,
		tenant, userID, currency).Scan(&id)
	if err != nil {
		t.Fatalf("seed user account: %v", err)
	}
	_, err = s.pool.Exec(context.Background(), `INSERT INTO account_balances (account_id, available_minor) VALUES ($1, $2)`, id, 0)
	if err != nil {
		t.Fatalf("seed balance: %v", err)
	}
	return id
}

// seedPlatformAccount creates a platform subject account.
func seedPlatformAccount(t *testing.T, s *Store, tenant, subject, currency string) int64 {
	t.Helper()
	var id int64
	err := s.pool.QueryRow(context.Background(), `
		INSERT INTO ledger_accounts (tenant_id, owner_type, currency, kind, subject, normal_side)
		VALUES ($1, 2, $2, 5, $3, (SELECT normal_side FROM chart_of_accounts WHERE subject = $3)) RETURNING id`,
		tenant, currency, subject).Scan(&id)
	if err != nil {
		t.Fatalf("seed platform account: %v", err)
	}
	_, err = s.pool.Exec(context.Background(), `INSERT INTO account_balances (account_id, available_minor) VALUES ($1, 0)`, id)
	if err != nil {
		t.Fatalf("seed platform balance: %v", err)
	}
	return id
}

func postingsCount(t *testing.T, s *Store, journalID int64) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM ledger_postings WHERE journal_id = $1`, journalID).Scan(&n); err != nil {
		t.Fatalf("count postings: %v", err)
	}
	return n
}

func journalCount(t *testing.T, s *Store) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM ledger_journals`).Scan(&n); err != nil {
		t.Fatalf("count journals: %v", err)
	}
	return n
}

func TestPostBalanced(t *testing.T) {
	s := setup(t)
	ctx := context.Background()
	user := seedUserAccount(t, s, "t1", "u1", "CNY")
	channel := seedPlatformAccount(t, s, "t1", "CHANNEL_IN_TRANSIT", "CNY")

	id, err := s.Post(ctx, PostParams{
		TenantID: "t1", JournalNo: "j1", BizType: "deposit", BizRef: "b1", Currency: "CNY",
		OperatorType: 1, OperatorID: "sys",
		Entries: []Entry{
			{AccountID: channel, Bucket: 1, Direction: "D", Amount: 100},
			{AccountID: user, Bucket: 1, Direction: "C", Amount: 100},
		},
	})
	if err != nil {
		t.Fatalf("Post balanced: %v", err)
	}
	if id <= 0 {
		t.Fatalf("expected journal id, got %d", id)
	}
	if n := postingsCount(t, s, id); n != 2 {
		t.Fatalf("expected 2 postings, got %d", n)
	}
}

func TestPostBalancedDebitCredit(t *testing.T) {
	s := setup(t)
	ctx := context.Background()
	user := seedUserAccount(t, s, "t1", "u1", "CNY")
	suspense := seedPlatformAccount(t, s, "t1", "SUSPENSE", "CNY")

	// A balanced journal needs equal debit and credit.
	_, err := s.Post(ctx, PostParams{
		TenantID: "t1", JournalNo: "j-bal", BizType: "adjust", BizRef: "b", Currency: "CNY",
		OperatorType: 1, OperatorID: "sys",
		Entries: []Entry{
			{AccountID: suspense, Bucket: 1, Direction: "D", Amount: 50},
			{AccountID: user, Bucket: 1, Direction: "C", Amount: 50},
		},
	})
	if err != nil {
		t.Fatalf("Post balanced debit/credit: %v", err)
	}
}

func TestPostUnbalanced(t *testing.T) {
	s := setup(t)
	ctx := context.Background()
	user := seedUserAccount(t, s, "t1", "u1", "CNY")

	before := journalCount(t, s)
	_, err := s.Post(ctx, PostParams{
		TenantID: "t1", JournalNo: "j-unbal", BizType: "adjust", BizRef: "b", Currency: "CNY",
		OperatorType: 1, OperatorID: "sys",
		Entries: []Entry{
			{AccountID: user, Bucket: 1, Direction: "D", Amount: 50},
		},
	})
	if err == nil {
		t.Fatalf("expected unbalanced journal to fail")
	}
	if after := journalCount(t, s); after != before {
		t.Fatalf("unbalanced journal left residue: before=%d after=%d", before, after)
	}
}

func TestPostCrossTenant(t *testing.T) {
	s := setup(t)
	ctx := context.Background()
	user := seedUserAccount(t, s, "t1", "u1", "CNY")
	revenue := seedPlatformAccount(t, s, "t2", "PLATFORM_REVENUE", "CNY")

	_, err := s.Post(ctx, PostParams{
		TenantID: "t1", JournalNo: "j-cross", BizType: "adjust", BizRef: "b", Currency: "CNY",
		OperatorType: 1, OperatorID: "sys",
		Entries: []Entry{
			{AccountID: revenue, Bucket: 1, Direction: "C", Amount: 100},
			{AccountID: user, Bucket: 1, Direction: "D", Amount: 100},
		},
	})
	if err == nil {
		t.Fatalf("expected cross-tenant journal to fail")
	}
}

func TestPostIdempotent(t *testing.T) {
	s := setup(t)
	ctx := context.Background()
	user := seedUserAccount(t, s, "t1", "u1", "CNY")
	suspense := seedPlatformAccount(t, s, "t1", "SUSPENSE", "CNY")

	params := PostParams{
		TenantID: "t1", JournalNo: "j-idem", BizType: "deposit", BizRef: "b", Currency: "CNY",
		OperatorType: 1, OperatorID: "sys",
		Entries: []Entry{
			{AccountID: suspense, Bucket: 1, Direction: "D", Amount: 10},
			{AccountID: user, Bucket: 1, Direction: "C", Amount: 10},
		},
	}
	first, err := s.Post(ctx, params)
	if err != nil {
		t.Fatalf("first Post: %v", err)
	}
	second, err := s.Post(ctx, params)
	if err != nil {
		t.Fatalf("second Post (idempotent): %v", err)
	}
	if second != first {
		t.Fatalf("idempotent replay returned different journal: first=%d second=%d", first, second)
	}
	if n := journalCount(t, s); n != 1 {
		t.Fatalf("idempotent replay created extra journal: count=%d", n)
	}
}

func TestPostInsufficientBalance(t *testing.T) {
	s := setup(t)
	ctx := context.Background()
	user := seedUserAccount(t, s, "t1", "u1", "CNY")
	revenue := seedPlatformAccount(t, s, "t1", "PLATFORM_REVENUE", "CNY")

	before := journalCount(t, s)
	_, err := s.Post(ctx, PostParams{
		TenantID: "t1", JournalNo: "j-insuf", BizType: "bet", BizRef: "b", Currency: "CNY",
		OperatorType: 1, OperatorID: "sys",
		Entries: []Entry{
			// debit the user wallet more than it holds; balance nonneg trigger must reject
			{AccountID: user, Bucket: 1, Direction: "D", Amount: 500},
			{AccountID: revenue, Bucket: 1, Direction: "C", Amount: 500},
		},
	})
	if err == nil {
		t.Fatalf("expected insufficient balance to fail")
	}
	if after := journalCount(t, s); after != before {
		t.Fatalf("insufficient balance left residue: before=%d after=%d", before, after)
	}
}

func TestPostConcurrentSameKey(t *testing.T) {
	s := setup(t)
	ctx := context.Background()
	user := seedUserAccount(t, s, "t1", "u1", "CNY")
	suspense := seedPlatformAccount(t, s, "t1", "SUSPENSE", "CNY")

	params := PostParams{
		TenantID: "t1", JournalNo: "j-conc", BizType: "deposit", BizRef: "b", Currency: "CNY",
		OperatorType: 1, OperatorID: "sys",
		Entries: []Entry{
			{AccountID: suspense, Bucket: 1, Direction: "D", Amount: 10},
			{AccountID: user, Bucket: 1, Direction: "C", Amount: 10},
		},
	}

	const n = 8
	type result struct {
		id  int64
		err error
	}
	ch := make(chan result, n)
	for i := 0; i < n; i++ {
		go func() {
			id, err := s.Post(ctx, params)
			ch <- result{id, err}
		}()
	}
	var ids []int64
	for i := 0; i < n; i++ {
		r := <-ch
		if r.err != nil {
			t.Fatalf("concurrent Post: %v", r.err)
		}
		ids = append(ids, r.id)
	}
	for _, id := range ids {
		if id != ids[0] {
			t.Fatalf("concurrent same key produced different journals: %v", ids)
		}
	}
	if n := journalCount(t, s); n != 1 {
		t.Fatalf("concurrent same key left %d journals, want 1", n)
	}
}

func TestPostIdempotencyConflict(t *testing.T) {
	s := setup(t)
	ctx := context.Background()
	user := seedUserAccount(t, s, "t1", "u1", "CNY")
	suspense := seedPlatformAccount(t, s, "t1", "SUSPENSE", "CNY")

	params := PostParams{
		TenantID: "t1", JournalNo: "j-conflict", BizType: "deposit", BizRef: "b", Currency: "CNY",
		OperatorType: 1, OperatorID: "sys",
		Entries: []Entry{
			{AccountID: suspense, Bucket: 1, Direction: "D", Amount: 10},
			{AccountID: user, Bucket: 1, Direction: "C", Amount: 10},
		},
	}
	if _, err := s.Post(ctx, params); err != nil {
		t.Fatalf("first Post: %v", err)
	}

	reordered := params
	reordered.Entries = []Entry{params.Entries[1], params.Entries[0]}
	if _, err := s.Post(ctx, reordered); err != nil {
		t.Fatalf("reordered replay should stay idempotent: %v", err)
	}

	changed := params
	changed.Entries = []Entry{
		{AccountID: suspense, Bucket: 1, Direction: "D", Amount: 11},
		{AccountID: user, Bucket: 1, Direction: "C", Amount: 11},
	}
	if _, err := s.Post(ctx, changed); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("different amount on same journal_no = %v, want ErrIdempotencyConflict", err)
	}
	if n := journalCount(t, s); n != 1 {
		t.Fatalf("conflicting replay created extra journals: %d", n)
	}
	if available, _, _, _, err := s.GetBalance(ctx, user); err != nil || available != 10 {
		t.Fatalf("conflicting replay changed balance: available=%d err=%v", available, err)
	}
}
