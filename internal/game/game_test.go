package game

import (
	"context"
	"os"
	"testing"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5/pgxpool"
)

const gameDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=game"
const gameLedgerDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=public_game"

func setupGame(t *testing.T) (*Store, *ledger.Store) {
	t.Helper()
	gp := mustPool(t, os.Getenv("TEST_GAME_DATABASE_URL"), gameDSN)
	lp := mustPool(t, os.Getenv("TEST_LEDGER_DATABASE_URL"), gameLedgerDSN)
	ctx := context.Background()

	if _, err := gp.Exec(ctx, "DROP SCHEMA IF EXISTS game CASCADE; CREATE SCHEMA game;"); err != nil {
		t.Fatalf("reset game schema: %v", err)
	}
	runMigration(t, gp, "../../db/game/migrations/001_init.sql")

	if _, err := lp.Exec(ctx, "DROP SCHEMA IF EXISTS public_game CASCADE; CREATE SCHEMA public_game;"); err != nil {
		t.Fatalf("reset ledger schema: %v", err)
	}
	runMigration(t, lp, "../../db/ledger/migrations/001_init.sql")
	if _, err := lp.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1','test','CNY')`); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}

	t.Cleanup(func() { gp.Close(); lp.Close() })
	return NewStore(gp), ledger.NewStore(lp)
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

func seedWallet(t *testing.T, lg *ledger.Store, tenantID, userID, currency string, available int64) int64 {
	t.Helper()
	ctx := context.Background()
	id, err := lg.CreateAccount(ctx, tenantID, userID, currency)
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	if available > 0 {
		transit, err := lg.EnsurePlatformAccount(ctx, tenantID, "CHANNEL_IN_TRANSIT", currency)
		if err != nil {
			t.Fatalf("transit: %v", err)
		}
		if _, err := lg.Post(ctx, ledger.PostParams{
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

func seedRound(t *testing.T, s *Store, tenantID, roundID string) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(), `
		INSERT INTO rounds (id, tenant_id, table_id, kind, round_no, status, lock_at)
		VALUES ($1, $2, 'table-1', 1, 1, 2, now() + interval '1 hour')`,
		roundID, tenantID); err != nil {
		t.Fatalf("seed round: %v", err)
	}
}

func TestPlaceBetFreezes(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")

	betID, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "game-1", "table-1", "CNY", 1000, "2.00", "main.player", "player", "bet-key-1")
	if err != nil {
		t.Fatalf("place bet: %v", err)
	}
	if betID == "" {
		t.Fatal("empty bet id")
	}

	av, fr, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatalf("balance: %v", err)
	}
	if av != 9000 || fr != 1000 {
		t.Fatalf("balance = %d/%d, want 9000/1000 (stake frozen)", av, fr)
	}
}

func TestPlaceBetIdempotent(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")

	id1, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "game-1", "table-1", "CNY", 1000, "2.00", "main.player", "player", "bet-key-1")
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	id2, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "game-1", "table-1", "CNY", 1000, "2.00", "main.player", "player", "bet-key-1")
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if id1 != id2 {
		t.Fatalf("idempotent mismatch: %s vs %s", id1, id2)
	}
	_, fr, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatalf("balance: %v", err)
	}
	if fr != 1000 {
		t.Fatalf("frozen = %d, want 1000 (not double-frozen)", fr)
	}
}

func TestSettleBetWin(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")

	betID, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "game-1", "table-1", "CNY", 1000, "2.00", "main.player", "player", "bet-key-1")
	if err != nil {
		t.Fatalf("place bet: %v", err)
	}
	if err := s.SettleBet(ctx, lg, "t1", betID, true, 2000); err != nil {
		t.Fatalf("settle win: %v", err)
	}

	av, fr, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatalf("balance: %v", err)
	}
	if av != 11000 || fr != 0 {
		t.Fatalf("balance after win = %d/%d, want 11000/0", av, fr)
	}
	var status int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM bets WHERE id = $1`, betID).Scan(&status); err != nil {
		t.Fatalf("query bet: %v", err)
	}
	if status != 4 {
		t.Fatalf("bet status = %d, want 4 (已结算)", status)
	}
}

func TestSettleBetLose(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")

	betID, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "game-1", "table-1", "CNY", 1000, "2.00", "main.player", "player", "bet-key-1")
	if err != nil {
		t.Fatalf("place bet: %v", err)
	}
	if err := s.SettleBet(ctx, lg, "t1", betID, false, 0); err != nil {
		t.Fatalf("settle lose: %v", err)
	}

	av, fr, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatalf("balance: %v", err)
	}
	if av != 9000 || fr != 0 {
		t.Fatalf("balance after lose = %d/%d, want 9000/0 (stake forfeited)", av, fr)
	}
}
