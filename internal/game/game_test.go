package game

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"bcgame/internal/gamecatalog"
	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const gameDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test_game?sslmode=disable&search_path=game"
const gameLedgerDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test_game?sslmode=disable&search_path=public_game"

func setupGame(t *testing.T) (*Store, *ledger.Store) {
	t.Helper()
	gp := mustPool(t, os.Getenv("TEST_GAME_DATABASE_URL"), gameDSN)
	lp := mustPool(t, os.Getenv("TEST_LEDGER_DATABASE_URL"), gameLedgerDSN)
	ctx := context.Background()

	if _, err := gp.Exec(ctx, "DROP SCHEMA IF EXISTS game CASCADE; CREATE SCHEMA game;"); err != nil {
		t.Fatalf("reset game schema: %v", err)
	}
	for _, name := range []string{"001_init.sql", "002_settlements.sql", "003_tables.sql", "004_active_round_unique.sql", "007_game_catalog.sql", "012_normalize_sicbo_game_id.sql"} {
		runMigration(t, gp, "../../db/game/migrations/"+name)
	}
	if _, err := gp.Exec(ctx, `
		INSERT INTO game_catalog (tenant_id, game_id, name, category, rule_version, asset_key, sort_order)
		VALUES ('t1', 'game-1', 'Test Game', 'test', '1.0.0', 'game-1', 1000)`); err != nil {
		t.Fatalf("seed catalog game: %v", err)
	}
	catalog, err := gamecatalog.NewStore(gp, gamecatalog.Config{Schema: "game"})
	if err != nil {
		t.Fatalf("new catalog: %v", err)
	}

	if _, err := lp.Exec(ctx, "DROP SCHEMA IF EXISTS public_game CASCADE; CREATE SCHEMA public_game;"); err != nil {
		t.Fatalf("reset ledger schema: %v", err)
	}
	runMigration(t, lp, "../../db/ledger/migrations/001_init.sql")
	if _, err := lp.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1','test','CNY')`); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}

	t.Cleanup(func() { gp.Close(); lp.Close() })
	return NewStore(gp, catalog), ledger.NewStore(lp)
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
		INSERT INTO game_tables (id, tenant_id, game_id, currency, min_bet_minor, max_bet_minor, status, odds_config)
		VALUES ('table-1', $1, 'game-1', 'CNY', 1, 1000000000, 1, '{}'::jsonb)
		ON CONFLICT (id) DO NOTHING`, tenantID); err != nil {
		t.Fatalf("seed table: %v", err)
	}
	if _, err := s.pool.Exec(context.Background(), `
		INSERT INTO rounds (id, tenant_id, table_id, kind, round_no, status, lock_at)
		VALUES ($1, $2, 'table-1', 1, 1, 2, now() + interval '1 hour')`,
		roundID, tenantID); err != nil {
		t.Fatalf("seed round: %v", err)
	}
}

// brokenLedgerStore points at a schema with no ledger tables, simulating the
// ledger database being unavailable while the game schema stays healthy.
func brokenLedgerStore(t *testing.T) *ledger.Store {
	t.Helper()
	pool := mustPool(t, os.Getenv("TEST_GAME_DATABASE_URL"), gameDSN)
	t.Cleanup(pool.Close)
	return ledger.NewStore(pool)
}

func testLedgerDSN() string {
	if dsn := os.Getenv("TEST_LEDGER_DATABASE_URL"); dsn != "" {
		return dsn
	}
	return gameLedgerDSN
}

func testGameDSN() string {
	if dsn := os.Getenv("TEST_GAME_DATABASE_URL"); dsn != "" {
		return dsn
	}
	return gameDSN
}

func lockRoundRow(t *testing.T, roundID string) func() {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, testGameDSN())
	if err != nil {
		t.Fatalf("connect round lock: %v", err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		conn.Close(ctx)
		t.Fatalf("begin round lock: %v", err)
	}
	if _, err := tx.Exec(ctx, `SELECT id FROM rounds WHERE id = $1 FOR UPDATE`, roundID); err != nil {
		tx.Rollback(ctx)
		conn.Close(ctx)
		t.Fatalf("lock round row: %v", err)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			tx.Rollback(ctx)
			conn.Close(ctx)
		})
	}
	t.Cleanup(release)
	return release
}

func waitForBlockedGameQueries(t *testing.T, fragment string, want int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, testGameDSN())
	if err != nil {
		t.Fatalf("connect game observer: %v", err)
	}
	defer conn.Close(ctx)
	for {
		var blocked int
		if err := conn.QueryRow(ctx, `
			SELECT count(*) FROM pg_stat_activity
			WHERE wait_event_type = 'Lock' AND query LIKE $1`, "%"+fragment+"%").Scan(&blocked); err != nil {
			t.Fatalf("observe game locks: %v", err)
		}
		if blocked >= want {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %d blocked game queries containing %q", want, fragment)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func lockLedgerAccount(t *testing.T, walletID int64) func() {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, testLedgerDSN())
	if err != nil {
		t.Fatalf("connect ledger lock: %v", err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		conn.Close(ctx)
		t.Fatalf("begin ledger lock: %v", err)
	}
	if _, err := tx.Exec(ctx, `SELECT id FROM ledger_accounts WHERE id = $1 FOR UPDATE`, walletID); err != nil {
		tx.Rollback(ctx)
		conn.Close(ctx)
		t.Fatalf("lock ledger account: %v", err)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			tx.Rollback(ctx)
			conn.Close(ctx)
		})
	}
	t.Cleanup(release)
	return release
}

func waitForBlockedLedgerQuery(t *testing.T, fragment string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, testLedgerDSN())
	if err != nil {
		t.Fatalf("connect ledger observer: %v", err)
	}
	defer conn.Close(ctx)
	for {
		var blocked int
		if err := conn.QueryRow(ctx, `
			SELECT count(*) FROM pg_stat_activity
			WHERE wait_event_type = 'Lock' AND query LIKE $1`, "%"+fragment+"%").Scan(&blocked); err != nil {
			t.Fatalf("observe ledger locks: %v", err)
		}
		if blocked > 0 {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for blocked ledger query containing %q", fragment)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func waitError(t *testing.T, ch <-chan error) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for goroutine")
		return nil
	}
}

func TestLockRoundWaitsForConcurrentPlaceBet(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")

	releaseLedger := lockLedgerAccount(t, walletID)
	placeDone := make(chan error, 1)
	go func() {
		_, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "game-1", "table-1", "CNY", 1000, "2.00", "main.player", "player", "lock-race")
		placeDone <- err
	}()
	waitForBlockedLedgerQuery(t, "FROM ledger_accounts")

	lockDone := make(chan error, 1)
	go func() { lockDone <- s.LockRound(ctx, "t1", "round-1") }()
	var lockReturnedEarly bool
	select {
	case <-lockDone:
		lockReturnedEarly = true
	case <-time.After(150 * time.Millisecond):
	}
	releaseLedger()
	if err := waitError(t, placeDone); err != nil {
		t.Fatalf("place bet: %v", err)
	}
	if !lockReturnedEarly {
		if err := waitError(t, lockDone); err != nil {
			t.Fatalf("lock round: %v", err)
		}
	}
	if lockReturnedEarly {
		t.Fatal("LockRound returned while PlaceBet was still completing")
	}
	if got := roundStatus(t, s, "round-1"); got != RoundStatusLocked {
		t.Fatalf("round status = %d, want %d", got, RoundStatusLocked)
	}
	if got := countRows(t, s, `SELECT count(*) FROM bets WHERE round_id = 'round-1' AND status = 2`); got != 1 {
		t.Fatalf("accepted bets = %d, want 1", got)
	}
	wantBalance(t, lg, walletID, 9000, 1000)
}

func TestCancelRoundWaitsForConcurrentPlaceBet(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")

	releaseLedger := lockLedgerAccount(t, walletID)
	placeDone := make(chan error, 1)
	go func() {
		_, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "game-1", "table-1", "CNY", 1000, "2.00", "main.player", "player", "cancel-race")
		placeDone <- err
	}()
	waitForBlockedLedgerQuery(t, "FROM ledger_accounts")

	cancelDone := make(chan error, 1)
	go func() {
		_, err := s.CancelRound(ctx, lg, "t1", "round-1")
		cancelDone <- err
	}()
	var cancelReturnedEarly bool
	select {
	case <-cancelDone:
		cancelReturnedEarly = true
	case <-time.After(150 * time.Millisecond):
	}
	releaseLedger()
	if err := waitError(t, placeDone); err != nil {
		t.Fatalf("place bet: %v", err)
	}
	if !cancelReturnedEarly {
		if err := waitError(t, cancelDone); err != nil {
			t.Fatalf("cancel round: %v", err)
		}
	}
	if cancelReturnedEarly {
		t.Fatal("CancelRound returned while PlaceBet was still completing")
	}
	if got := roundStatus(t, s, "round-1"); got != RoundStatusCancelled {
		t.Fatalf("round status = %d, want %d", got, RoundStatusCancelled)
	}
	if got := countRows(t, s, `SELECT count(*) FROM bets WHERE round_id = 'round-1' AND status = 5`); got != 1 {
		t.Fatalf("cancelled bets = %d, want 1", got)
	}
	wantBalance(t, lg, walletID, 10000, 0)
}

func TestPlaceBetRejectsInvalidDiceSelection(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, 1)
	seedRound(t, s, "t1", "round-1")

	if _, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "dice.sicbo", "table-1", "CNY", 1000, "2.00", "main.big", "invalid", "invalid-dice-selection"); err == nil {
		t.Fatal("PlaceBet must reject an invalid dice selection")
	}
	if got := countRows(t, s, `SELECT count(*) FROM bets`); got != 0 {
		t.Fatalf("bets = %d, want 0", got)
	}
	if got := countRows(t, s, `SELECT count(*) FROM bet_idempotency`); got != 0 {
		t.Fatalf("claims = %d, want 0", got)
	}
	wantBalance(t, lg, walletID, 10000, 0)
}

func TestPlaceBetUsesRegisteredGameValidator(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedGameTable(t, s, "t1", "table-1", "custom.game", "CNY", 100, 5000, 1)
	seedRound(t, s, "t1", "round-1")
	s = s.WithBetValidators(map[string]BetValidator{
		"custom.game": func(selection string) error {
			if selection != "red" {
				return errors.New("custom: invalid color")
			}
			return nil
		},
	})
	if _, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "custom.game", "table-1", "CNY", 1000, "2.00", "color", "blue", "custom-invalid"); err == nil {
		t.Fatal("PlaceBet must use the registered game validator")
	}
	if got := countRows(t, s, `SELECT count(*) FROM bet_idempotency`); got != 0 {
		t.Fatalf("claims = %d, want 0", got)
	}
	wantBalance(t, lg, walletID, 10000, 0)
}

func TestDrawRoundRejectsInvalidDiceResult(t *testing.T) {
	s, _ := setupGame(t)
	ctx := context.Background()
	seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, 1)
	seedRoundStatus(t, s, "round-1", RoundStatusLocked)

	if err := s.DrawRound(ctx, "t1", "round-1", "7,1,1", nil); err == nil {
		t.Fatal("DrawRound must reject an invalid dice result")
	}
	if got := roundStatus(t, s, "round-1"); got != RoundStatusLocked {
		t.Fatalf("round status = %d, want %d", got, RoundStatusLocked)
	}
}

func TestVoidRoundFailureRemainsRetryable(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, 1)
	seedRound(t, s, "t1", "round-1")
	betID, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "dice.sicbo", "table-1", "CNY", 1000, "2.00", "main.big", "big", "void-retry")
	if err != nil {
		t.Fatalf("place bet: %v", err)
	}
	if err := s.LockRound(ctx, "t1", "round-1"); err != nil {
		t.Fatalf("lock: %v", err)
	}
	if err := s.DrawRound(ctx, "t1", "round-1", "4,3,4", nil); err != nil {
		t.Fatalf("draw: %v", err)
	}
	if _, err := s.SettleRound(ctx, lg, "t1", "round-1"); err != nil {
		t.Fatalf("settle: %v", err)
	}

	revenueID, err := lg.EnsurePlatformAccount(ctx, "t1", "PLATFORM_REVENUE", "CNY")
	if err != nil {
		t.Fatalf("revenue account: %v", err)
	}
	if _, err := lg.Post(ctx, ledger.PostParams{
		TenantID: "t1", JournalNo: "test:spend-winnings", BizType: "adjust", BizRef: betID, Currency: "CNY",
		OperatorType: 1, OperatorID: "test",
		Entries: []ledger.Entry{
			{AccountID: walletID, Bucket: 1, Direction: "D", Amount: 10500},
			{AccountID: revenueID, Bucket: 1, Direction: "C", Amount: 10500},
		},
	}); err != nil {
		t.Fatalf("spend winnings: %v", err)
	}
	wantBalance(t, lg, walletID, 500, 0)

	stats, err := s.VoidRound(ctx, lg, "t1", "round-1")
	if err == nil {
		t.Fatal("void must fail when the profit cannot be clawed back")
	}
	if stats.Scanned != 1 || stats.Refunded != 0 || stats.Errors != 1 {
		t.Fatalf("failed void stats = %+v, want scanned 1 refunded 0 errors 1", stats)
	}
	if got := roundStatus(t, s, "round-1"); got != RoundStatusSettled {
		t.Fatalf("round status after failed void = %d, want %d", got, RoundStatusSettled)
	}
	if got := betStatusOf(t, s, betID); got != BetStatusSettled {
		t.Fatalf("bet status after failed void = %d, want %d", got, BetStatusSettled)
	}
	wantBalance(t, lg, walletID, 500, 0)

	if _, err := lg.Post(ctx, ledger.PostParams{
		TenantID: "t1", JournalNo: "test:restore-for-void", BizType: "adjust", BizRef: betID, Currency: "CNY",
		OperatorType: 1, OperatorID: "test",
		Entries: []ledger.Entry{
			{AccountID: revenueID, Bucket: 1, Direction: "D", Amount: 1000},
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: 1000},
		},
	}); err != nil {
		t.Fatalf("restore balance: %v", err)
	}
	stats, err = s.VoidRound(ctx, lg, "t1", "round-1")
	if err != nil {
		t.Fatalf("retry void: %v", err)
	}
	if stats.Scanned != 1 || stats.Refunded != 1 || stats.Errors != 0 {
		t.Fatalf("retry stats = %+v, want scanned 1 refunded 1 errors 0", stats)
	}
	if got := roundStatus(t, s, "round-1"); got != RoundStatusVoided {
		t.Fatalf("round status = %d, want %d", got, RoundStatusVoided)
	}
	if got := betStatusOf(t, s, betID); got != BetStatusReversed {
		t.Fatalf("bet status = %d, want %d", got, BetStatusReversed)
	}
	wantBalance(t, lg, walletID, 500, 0)
}

// mustPlaceBet places the standard u1/round-1 CNY 1000 bet under the given key.
func mustPlaceBet(t *testing.T, s *Store, lg *ledger.Store, key string) string {
	t.Helper()
	id, err := s.PlaceBet(context.Background(), lg, "t1", "u1", "round-1", "game-1", "table-1", "CNY", 1000, "2.00", "main.player", "player", key)
	if err != nil {
		t.Fatalf("place bet %q: %v", key, err)
	}
	return id
}

func wantBalance(t *testing.T, lg *ledger.Store, walletID, wantAvailable, wantFrozen int64) {
	t.Helper()
	av, fr, _, _, err := lg.GetBalance(context.Background(), walletID)
	if err != nil {
		t.Fatalf("get balance: %v", err)
	}
	if av != wantAvailable || fr != wantFrozen {
		t.Fatalf("balance = %d/%d, want %d/%d", av, fr, wantAvailable, wantFrozen)
	}
}

func countRows(t *testing.T, s *Store, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	return n
}

func betStatusOf(t *testing.T, s *Store, betID string) int16 {
	t.Helper()
	var status int16
	if err := s.pool.QueryRow(context.Background(), `SELECT status FROM bets WHERE id = $1`, betID).Scan(&status); err != nil {
		t.Fatalf("query bet status: %v", err)
	}
	return status
}

func TestPlaceBetRejectsMissingCatalog(t *testing.T) {
	base, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, base, "t1", "round-1")

	// A store assembled without the mandatory catalog must fail closed rather
	// than silently bypassing the operational betting switches.
	s := &Store{pool: base.pool, betValidators: base.betValidators}
	if _, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "game-1", "table-1", "CNY", 1000, "2.00", "main.player", "player", "missing-catalog"); err == nil || !strings.Contains(err.Error(), "catalog") {
		t.Fatalf("place bet without catalog = %v, want catalog dependency error", err)
	}
	wantBalance(t, lg, walletID, 10000, 0)
	var bets int
	if err := base.pool.QueryRow(ctx, `SELECT count(*) FROM bets`).Scan(&bets); err != nil {
		t.Fatal(err)
	}
	if bets != 0 {
		t.Fatalf("bets without catalog = %d, want 0", bets)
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

// Ledger outage during place: the call fails without moving funds; no bet row
// exists. After recovery the same key heals into exactly one bet with a
// single freeze.
func TestPlaceBetLedgerDownThenHeals(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")

	if _, err := s.PlaceBet(ctx, brokenLedgerStore(t), "t1", "u1", "round-1", "game-1", "table-1", "CNY", 1000, "2.00", "main.player", "player", "bet-key-1"); err == nil {
		t.Fatal("place must fail while the ledger is down")
	}
	wantBalance(t, lg, walletID, 10000, 0)
	if n := countRows(t, s, `SELECT count(*) FROM bets`); n != 0 {
		t.Fatalf("bets during outage = %d, want 0", n)
	}

	betID := mustPlaceBet(t, s, lg, "bet-key-1")
	wantBalance(t, lg, walletID, 9000, 1000)
	if n := countRows(t, s, `SELECT count(*) FROM bet_idempotency WHERE idempotency_key = 'bet-key-1'`); n != 1 {
		t.Fatalf("claims = %d, want 1", n)
	}
	if n := countRows(t, s, `SELECT count(*) FROM bets`); n != 1 {
		t.Fatalf("bets after recovery = %d, want 1", n)
	}

	// A further retry is a no-op returning the same bet.
	if again := mustPlaceBet(t, s, lg, "bet-key-1"); again != betID {
		t.Fatalf("retry id = %q, want %q", again, betID)
	}
	wantBalance(t, lg, walletID, 9000, 1000)
}

// Crash window: the claim row committed but the bet row never did. The same
// key must complete the bet and freeze exactly once.
func TestPlaceBetHealsMissingBet(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")

	requestJSON, requestHash, err := encodeBetRequest("u1", "round-1", "game-1", "table-1", "CNY", 1000, "2.00", "main.player", "player")
	if err != nil {
		t.Fatalf("encode request: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO bet_idempotency (tenant_id, idempotency_key, bet_id, request_json, request_hash)
		VALUES ('t1', 'bet-key-crash', 'bet-crash', $1::jsonb, $2)`, string(requestJSON), requestHash); err != nil {
		t.Fatalf("seed claim: %v", err)
	}

	betID := mustPlaceBet(t, s, lg, "bet-key-crash")
	if betID != "bet-crash" {
		t.Fatalf("bet id = %q, want bet-crash (original claim)", betID)
	}
	wantBalance(t, lg, walletID, 9000, 1000)
	if n := countRows(t, s, `SELECT count(*) FROM bets`); n != 1 {
		t.Fatalf("bets = %d, want 1", n)
	}
	frozen, err := lg.JournalExists(ctx, "bet:"+betID)
	if err != nil {
		t.Fatalf("journal exists: %v", err)
	}
	if !frozen {
		t.Fatal("freeze journal bet:<bet_id> missing")
	}

	// A further retry is a no-op.
	if again := mustPlaceBet(t, s, lg, "bet-key-crash"); again != betID {
		t.Fatalf("retry id = %q, want %q", again, betID)
	}
	wantBalance(t, lg, walletID, 9000, 1000)
}

func TestPlaceBetHealingAfterCancelRefundsOrphanedFreeze(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")
	requestJSON, requestHash, err := encodeBetRequest("u1", "round-1", "game-1", "table-1", "CNY", 1000, "2.00", "main.player", "player")
	if err != nil {
		t.Fatalf("encode request: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO bet_idempotency (tenant_id, idempotency_key, bet_id, request_json, request_hash)
		VALUES ('t1', 'bet-key-crash-cancel', 'bet-crash-cancel', $1::jsonb, $2)`, string(requestJSON), requestHash); err != nil {
		t.Fatalf("seed claim: %v", err)
	}
	if _, err := lg.Post(ctx, ledger.PostParams{
		TenantID: "t1", JournalNo: "bet:bet-crash-cancel", BizType: "bet", BizRef: "bet-crash-cancel", Currency: "CNY",
		OperatorType: 2, OperatorID: "u1",
		Entries: []ledger.Entry{
			{AccountID: walletID, Bucket: 1, Direction: "D", Amount: 1000},
			{AccountID: walletID, Bucket: 2, Direction: "C", Amount: 1000},
		},
	}); err != nil {
		t.Fatalf("seed orphaned freeze: %v", err)
	}
	if _, err := s.CancelRound(ctx, lg, "t1", "round-1"); err != nil {
		t.Fatalf("cancel round: %v", err)
	}

	if _, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "game-1", "table-1", "CNY", 1000, "2.00", "main.player", "player", "bet-key-crash-cancel"); err == nil {
		t.Fatal("healing a cancelled round must not insert an accepted bet")
	} else {
		if !errors.Is(err, ErrRoundNotOpen) {
			t.Fatalf("frozen healing error = %v, want ErrRoundNotOpen", err)
		}
		if err.Error() != "game: round not open for betting" {
			t.Fatalf("frozen healing error = %q, want game: round not open for betting", err)
		}
	}
	if got := countRows(t, s, `SELECT count(*) FROM bets`); got != 0 {
		t.Fatalf("bets = %d, want 0", got)
	}
	if got := countRows(t, s, `SELECT count(*) FROM bet_idempotency`); got != 0 {
		t.Fatalf("claims = %d, want 0", got)
	}
	wantBalance(t, lg, walletID, 10000, 0)
	refunded, err := lg.JournalExists(ctx, "refund:bet-crash-cancel")
	if err != nil || !refunded {
		t.Fatalf("refund journal exists = %v, err = %v", refunded, err)
	}
}

func TestPlaceBetRejectsClosedRoundWithSentinel(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedGameTable(t, s, "t1", "table-1", "game-1", "CNY", 100, 5000, 1)
	seedRoundStatus(t, s, "round-1", RoundStatusLocked)

	_, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "game-1", "table-1", "CNY", 1000, "2.00", "main.player", "player", "closed-round")
	if !errors.Is(err, ErrRoundNotOpen) {
		t.Fatalf("closed round error = %v, want ErrRoundNotOpen", err)
	}
	if err.Error() != "game: round not open for betting" {
		t.Fatalf("closed round error = %q, want game: round not open for betting", err)
	}
	if got := countRows(t, s, `SELECT count(*) FROM bet_idempotency`); got != 0 {
		t.Fatalf("claims = %d, want 0", got)
	}
	wantBalance(t, lg, walletID, 10000, 0)
}

func TestPlaceBetRejectsSameKeyAfterPlacedWithDifferentRequest(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")
	betID := mustPlaceBet(t, s, lg, "placed-request-conflict")

	if _, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "game-1", "table-1", "CNY", 500, "2.00", "main.player", "player", "placed-request-conflict"); err == nil {
		t.Fatal("same-key retry with different parameters must be rejected even after placement")
	} else {
		if !errors.Is(err, ErrBetIdempotencyConflict) {
			t.Fatalf("conflicting retry error = %v, want ErrBetIdempotencyConflict", err)
		}
		if err.Error() != "game: idempotency key reused with a different bet request" {
			t.Fatalf("conflicting retry error = %q, want game: idempotency key reused with a different bet request", err)
		}
	}
	if got := betStatusOf(t, s, betID); got != BetStatusAccepted {
		t.Fatalf("original bet status = %d, want %d", got, BetStatusAccepted)
	}
	wantBalance(t, lg, walletID, 9000, 1000)
}

func TestPlaceBetOrphanRefundUsesOriginalRequest(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")
	betID, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "game-1", "table-1", "CNY", 1000, "2.00", "main.player", "player", "orphan-original")
	if err != nil {
		t.Fatalf("place original bet: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM bet_items WHERE bet_id = $1`, betID); err != nil {
		t.Fatalf("delete bet item: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM bets WHERE id = $1`, betID); err != nil {
		t.Fatalf("delete bet: %v", err)
	}
	if _, err := s.CancelRound(ctx, lg, "t1", "round-1"); err != nil {
		t.Fatalf("cancel round: %v", err)
	}

	otherWallet := seedWallet(t, lg, "t1", "u2", "CNY", 10000)
	transit, err := lg.EnsurePlatformAccount(ctx, "t1", "CHANNEL_IN_TRANSIT", "CNY")
	if err != nil {
		t.Fatalf("transit: %v", err)
	}
	if _, err := lg.Post(ctx, ledger.PostParams{
		TenantID: "t1", JournalNo: "test:freeze-u2", BizType: "adjust", BizRef: "u2", Currency: "CNY",
		OperatorType: 1, OperatorID: "test",
		Entries: []ledger.Entry{
			{AccountID: transit, Bucket: 1, Direction: "D", Amount: 500},
			{AccountID: otherWallet, Bucket: 2, Direction: "C", Amount: 500},
		},
	}); err != nil {
		t.Fatalf("freeze u2 funds: %v", err)
	}

	if _, err := s.PlaceBet(ctx, lg, "t1", "u2", "round-1", "game-1", "table-1", "CNY", 500, "2.00", "main.player", "player", "orphan-original"); err == nil {
		t.Fatal("same-key retry with a different request must be rejected")
	}
	if got := countRows(t, s, `SELECT count(*) FROM bet_idempotency WHERE idempotency_key = 'orphan-original'`); got != 1 {
		t.Fatalf("claims = %d, want 1 (conflict must retain the original claim)", got)
	}
	if got := countRows(t, s, `SELECT count(*) FROM bets`); got != 0 {
		t.Fatalf("bets = %d, want 0", got)
	}
	refunded, err := lg.JournalExists(ctx, "refund:"+betID)
	if err != nil {
		t.Fatalf("check refund: %v", err)
	}
	if refunded {
		t.Fatal("conflicting retry must not refund the original freeze")
	}
	wantBalance(t, lg, walletID, 9000, 1000)
	wantBalance(t, lg, otherWallet, 10000, 500)
}

func TestPlaceBetFrozenHealingRevalidatesTable(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")
	betID, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "game-1", "table-1", "CNY", 1000, "2.00", "main.player", "player", "frozen-revalidate")
	if err != nil {
		t.Fatalf("place bet: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM bet_items WHERE bet_id = $1`, betID); err != nil {
		t.Fatalf("delete bet item: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM bets WHERE id = $1`, betID); err != nil {
		t.Fatalf("delete bet: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE game_tables SET status = 3 WHERE id = 'table-1'`); err != nil {
		t.Fatalf("close table: %v", err)
	}

	if _, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "game-1", "table-1", "CNY", 1000, "2.00", "main.player", "player", "frozen-revalidate"); err == nil {
		t.Fatal("frozen healing must revalidate the table before inserting a bet")
	}
	if got := countRows(t, s, `SELECT count(*) FROM bets`); got != 0 {
		t.Fatalf("bets = %d, want 0", got)
	}
	wantBalance(t, lg, walletID, 10000, 0)
}

func TestCancelRoundConcurrentCallsAreIdempotent(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")
	betID := mustPlaceBet(t, s, lg, "concurrent-cancel")

	releaseRound := lockRoundRow(t, "round-1")
	const workers = 2
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func() {
			_, err := s.CancelRound(ctx, lg, "t1", "round-1")
			errs <- err
		}()
	}
	waitForBlockedGameQueries(t, "UPDATE rounds", workers)
	releaseRound()
	for i := 0; i < workers; i++ {
		if err := waitError(t, errs); err != nil {
			t.Fatalf("concurrent cancel: %v", err)
		}
	}
	if got := roundStatus(t, s, "round-1"); got != RoundStatusCancelled {
		t.Fatalf("round status = %d, want %d", got, RoundStatusCancelled)
	}
	if got := betStatusOf(t, s, betID); got != BetStatusCancelled {
		t.Fatalf("bet status = %d, want %d", got, BetStatusCancelled)
	}
	var endedAt time.Time
	if err := s.pool.QueryRow(ctx, `SELECT ended_at FROM rounds WHERE id = 'round-1'`).Scan(&endedAt); err != nil {
		t.Fatalf("read ended_at: %v", err)
	}
	if endedAt.IsZero() {
		t.Fatalf("ended_at = %v, want populated", endedAt)
	}
	wantBalance(t, lg, walletID, 10000, 0)
}

// Concurrent same-key placements converge on one bet and a single freeze.
func TestPlaceBetConcurrentSameKey(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")

	const workers = 2
	ids := make(chan string, workers)
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func() {
			id, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "game-1", "table-1", "CNY", 1000, "2.00", "main.player", "player", "bet-key-race")
			ids <- id
			errs <- err
		}()
	}
	seen := map[string]bool{}
	for i := 0; i < workers; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent place: %v", err)
		}
		seen[<-ids] = true
	}
	if len(seen) != 1 {
		t.Fatalf("concurrent places returned %d distinct ids, want 1", len(seen))
	}
	wantBalance(t, lg, walletID, 9000, 1000)
	if n := countRows(t, s, `SELECT count(*) FROM bets`); n != 1 {
		t.Fatalf("bets = %d, want 1", n)
	}
	if n := countRows(t, s, `SELECT count(*) FROM bet_items`); n != 1 {
		t.Fatalf("bet_items = %d, want 1", n)
	}
}

func TestSettleRoundConcurrentCallsAreIdempotent(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, 1)
	seedRound(t, s, "t1", "round-1")
	if _, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "dice.sicbo", "table-1", "CNY", 1000, "2.00", "main.big", "big", "concurrent-settle"); err != nil {
		t.Fatalf("place bet: %v", err)
	}
	if err := s.LockRound(ctx, "t1", "round-1"); err != nil {
		t.Fatalf("lock: %v", err)
	}
	if err := s.DrawRound(ctx, "t1", "round-1", "4,3,4", nil); err != nil {
		t.Fatalf("draw: %v", err)
	}

	releaseRound := lockRoundRow(t, "round-1")
	const workers = 2
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func() {
			_, err := s.SettleRound(ctx, lg, "t1", "round-1")
			errs <- err
		}()
	}
	waitForBlockedGameQueries(t, "UPDATE rounds SET status", workers)
	releaseRound()
	for i := 0; i < workers; i++ {
		if err := waitError(t, errs); err != nil {
			t.Fatalf("concurrent settle: %v", err)
		}
	}
	if got := roundStatus(t, s, "round-1"); got != RoundStatusSettled {
		t.Fatalf("round status = %d, want %d", got, RoundStatusSettled)
	}
	wantBalance(t, lg, walletID, 11000, 0)
}

// Insufficient balance: rejected with no claim row left behind and no balance
// movement.
func TestPlaceBetInsufficientLeavesNoClaim(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 500)
	seedRound(t, s, "t1", "round-1")

	if _, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "game-1", "table-1", "CNY", 1000, "2.00", "main.player", "player", "bet-key-1"); err == nil {
		t.Fatal("insufficient balance must be rejected")
	}
	wantBalance(t, lg, walletID, 500, 0)
	if n := countRows(t, s, `SELECT count(*) FROM bet_idempotency`); n != 0 {
		t.Fatalf("claims = %d, want 0 (no claim left behind)", n)
	}
	if n := countRows(t, s, `SELECT count(*) FROM bets`); n != 0 {
		t.Fatalf("bets = %d, want 0", n)
	}
}

// A normal settle records the settlement intent before the payout journal so a
// crash between the two can be swept.
func TestSettleRecordsIntent(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")
	betID := mustPlaceBet(t, s, lg, "bet-key-1")

	if err := s.SettleBet(ctx, lg, "t1", betID, true, 2000); err != nil {
		t.Fatalf("settle win: %v", err)
	}

	var win bool
	var payout int64
	if err := s.pool.QueryRow(ctx, `
		SELECT win, payout_minor FROM bet_settlements WHERE bet_id = $1 AND tenant_id = 't1'`,
		betID).Scan(&win, &payout); err != nil {
		t.Fatalf("read settlement intent: %v", err)
	}
	if !win || payout != 2000 {
		t.Fatalf("intent = win %v payout %d, want win true payout 2000", win, payout)
	}
	if n := countRows(t, s, `SELECT count(*) FROM bet_settlements WHERE bet_id = $1`, betID); n != 1 {
		t.Fatalf("intent rows = %d, want 1", n)
	}
}

// Replaying a bet with a different win/payout than the recorded intent is
// rejected: the intent is the immutable settlement parameter set.
func TestSettleRejectsConflictingIntent(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")
	betID := mustPlaceBet(t, s, lg, "bet-key-1")

	if _, err := s.pool.Exec(ctx, `
		INSERT INTO bet_settlements (bet_id, tenant_id, win, payout_minor)
		VALUES ($1, 't1', true, 2000)`, betID); err != nil {
		t.Fatalf("seed intent: %v", err)
	}

	err := s.SettleBet(ctx, lg, "t1", betID, false, 0)
	if err == nil || !strings.Contains(err.Error(), "intent mismatch") {
		t.Fatalf("conflicting settle: err = %v, want intent mismatch", err)
	}
	if st := betStatusOf(t, s, betID); st != 2 {
		t.Fatalf("status = %d, want 2 (accepted)", st)
	}
	wantBalance(t, lg, walletID, 9000, 1000)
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

func TestSettleBetWinAtStake(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")
	betID := mustPlaceBet(t, s, lg, "bet-key-return-stake")

	if err := s.SettleBet(ctx, lg, "t1", betID, true, 1000); err != nil {
		t.Fatalf("settle return-stake win: %v", err)
	}
	wantBalance(t, lg, walletID, 10000, 0)
	if st := betStatusOf(t, s, betID); st != BetStatusSettled {
		t.Fatalf("status = %d, want %d", st, BetStatusSettled)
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

// Ledger outage during settle: the call fails, the bet stays accepted and no
// funds move. After recovery the retry pays out exactly once.
func TestSettleLedgerDownThenRetry(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")
	betID := mustPlaceBet(t, s, lg, "bet-key-1")

	if err := s.SettleBet(ctx, brokenLedgerStore(t), "t1", betID, true, 2000); err == nil {
		t.Fatal("settle must fail while the ledger is down")
	}
	if st := betStatusOf(t, s, betID); st != 2 {
		t.Fatalf("status during outage = %d, want 2 (accepted)", st)
	}
	wantBalance(t, lg, walletID, 9000, 1000)

	if err := s.SettleBet(ctx, lg, "t1", betID, true, 2000); err != nil {
		t.Fatalf("settle after recovery: %v", err)
	}
	if st := betStatusOf(t, s, betID); st != 4 {
		t.Fatalf("status after recovery = %d, want 4 (settled)", st)
	}
	wantBalance(t, lg, walletID, 11000, 0)
}

// Crash window: the settle journal committed but the bet status update never
// did. The retry must not pay twice and must finalize the bet.
func TestSettleHealsJournalWithoutStatus(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")
	betID := mustPlaceBet(t, s, lg, "bet-key-1")

	revenueID, err := lg.EnsurePlatformAccount(ctx, "t1", "PLATFORM_REVENUE", "CNY")
	if err != nil {
		t.Fatalf("revenue account: %v", err)
	}
	// Simulate a crash after Post("settle:<bet_id>") but before status=4.
	if _, err := lg.Post(ctx, ledger.PostParams{
		TenantID:     "t1",
		JournalNo:    "settle:" + betID,
		BizType:      "payout",
		BizRef:       betID,
		Currency:     "CNY",
		OperatorType: 1,
		OperatorID:   "system",
		Entries: []ledger.Entry{
			{AccountID: walletID, Bucket: 2, Direction: "D", Amount: 1000},  // frozen down
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: 2000},  // available up
			{AccountID: revenueID, Bucket: 1, Direction: "D", Amount: 1000}, // revenue down profit
		},
	}); err != nil {
		t.Fatalf("seed settle journal: %v", err)
	}
	wantBalance(t, lg, walletID, 11000, 0) // payout already credited
	if st := betStatusOf(t, s, betID); st != 2 {
		t.Fatalf("seeded status = %d, want 2 (crash before status update)", st)
	}

	if err := s.SettleBet(ctx, lg, "t1", betID, true, 2000); err != nil {
		t.Fatalf("settle after crash: %v", err)
	}
	if st := betStatusOf(t, s, betID); st != 4 {
		t.Fatalf("status = %d, want 4 (settled)", st)
	}
	wantBalance(t, lg, walletID, 11000, 0) // no double payout
	if n := countRows(t, s, `SELECT count(*) FROM bet_items WHERE bet_id = $1 AND status = 2 AND payout_minor = 2000`, betID); n != 1 {
		t.Fatalf("won items = %d, want 1", n)
	}
}

// Repeated settle is an idempotent success: nil and no balance movement.
func TestSettleIdempotentOnSettledBet(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")
	betID := mustPlaceBet(t, s, lg, "bet-key-1")

	if err := s.SettleBet(ctx, lg, "t1", betID, true, 2000); err != nil {
		t.Fatalf("first settle: %v", err)
	}
	wantBalance(t, lg, walletID, 11000, 0)

	if err := s.SettleBet(ctx, lg, "t1", betID, true, 2000); err != nil {
		t.Fatalf("second settle must be idempotent nil, got %v", err)
	}
	if st := betStatusOf(t, s, betID); st != 4 {
		t.Fatalf("status = %d, want 4", st)
	}
	wantBalance(t, lg, walletID, 11000, 0)
}

// A win whose payout is below the stake is invalid input: rejected before any
// ledger movement, bet stays accepted.
func TestSettleRejectsPayoutBelowStake(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")
	betID := mustPlaceBet(t, s, lg, "bet-key-1")

	if err := s.SettleBet(ctx, lg, "t1", betID, true, 500); err == nil {
		t.Fatal("win payout below stake must be rejected")
	}
	if st := betStatusOf(t, s, betID); st != 2 {
		t.Fatalf("status = %d, want 2 (accepted)", st)
	}
	wantBalance(t, lg, walletID, 9000, 1000)
}

// Crash window after the payout journal but before the status flip: the sweep
// replays SettleBet from the recorded intent, finalizes the bet without paying
// twice, and is empty on the next run.
func TestSweepFinalizesCrashWindow(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")
	betID := mustPlaceBet(t, s, lg, "bet-key-1")

	revenueID, err := lg.EnsurePlatformAccount(ctx, "t1", "PLATFORM_REVENUE", "CNY")
	if err != nil {
		t.Fatalf("revenue account: %v", err)
	}
	// Simulate a crash after Post("settle:<bet_id>") and the intent insert but
	// before the bet status update.
	if _, err := lg.Post(ctx, ledger.PostParams{
		TenantID:     "t1",
		JournalNo:    "settle:" + betID,
		BizType:      "payout",
		BizRef:       betID,
		Currency:     "CNY",
		OperatorType: 1,
		OperatorID:   "system",
		Entries: []ledger.Entry{
			{AccountID: walletID, Bucket: 2, Direction: "D", Amount: 1000},
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: 2000},
			{AccountID: revenueID, Bucket: 1, Direction: "D", Amount: 1000},
		},
	}); err != nil {
		t.Fatalf("seed settle journal: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO bet_settlements (bet_id, tenant_id, win, payout_minor)
		VALUES ($1, 't1', true, 2000)`, betID); err != nil {
		t.Fatalf("seed intent: %v", err)
	}
	wantBalance(t, lg, walletID, 11000, 0)
	if st := betStatusOf(t, s, betID); st != 2 {
		t.Fatalf("seeded status = %d, want 2", st)
	}

	stats, err := s.SweepUnfinishedSettlements(ctx, lg, 0)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if stats.Scanned != 1 || stats.Finalized != 1 || stats.Errors != 0 {
		t.Fatalf("stats = %+v, want scanned 1 finalized 1 errors 0", stats)
	}
	if st := betStatusOf(t, s, betID); st != 4 {
		t.Fatalf("status = %d, want 4 (settled)", st)
	}
	wantBalance(t, lg, walletID, 11000, 0) // no double payout

	stats, err = s.SweepUnfinishedSettlements(ctx, lg, 0)
	if err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if stats.Scanned != 0 || stats.Finalized != 0 || stats.Errors != 0 {
		t.Fatalf("second stats = %+v, want all zero", stats)
	}
}

// Without a recorded intent the sweep leaves the accepted bet alone: it only
// replays settlement sagas that already committed their intent.
func TestSweepSkipsBetsWithoutIntent(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")
	betID := mustPlaceBet(t, s, lg, "bet-key-1")

	stats, err := s.SweepUnfinishedSettlements(ctx, lg, 0)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if stats.Scanned != 0 || stats.Finalized != 0 || stats.Errors != 0 {
		t.Fatalf("stats = %+v, want all zero", stats)
	}
	if st := betStatusOf(t, s, betID); st != 2 {
		t.Fatalf("status = %d, want 2 (untouched)", st)
	}
	wantBalance(t, lg, walletID, 9000, 1000)
}

// A bad intent (win with payout below stake) fails only that bet; the rest of
// the batch still finalizes and the error is reported.
func TestSweepContinuesOnError(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedRound(t, s, "t1", "round-1")
	goodID := mustPlaceBet(t, s, lg, "bet-key-good")
	badID := mustPlaceBet(t, s, lg, "bet-key-bad")

	if _, err := s.pool.Exec(ctx, `
		INSERT INTO bet_settlements (bet_id, tenant_id, win, payout_minor)
		VALUES ($1, 't1', true, 2000), ($2, 't1', true, 1)`, goodID, badID); err != nil {
		t.Fatalf("seed intents: %v", err)
	}

	stats, err := s.SweepUnfinishedSettlements(ctx, lg, 0)
	if err == nil {
		t.Fatal("sweep must report the failing bet")
	}
	if stats.Scanned != 2 || stats.Finalized != 1 || stats.Errors != 1 {
		t.Fatalf("stats = %+v, want scanned 2 finalized 1 errors 1", stats)
	}
	if st := betStatusOf(t, s, goodID); st != 4 {
		t.Fatalf("good bet status = %d, want 4", st)
	}
	if st := betStatusOf(t, s, badID); st != 2 {
		t.Fatalf("bad bet status = %d, want 2 (still retryable)", st)
	}
	// One win: 8000 available + 2000 payout = 10000, the bad bet's stake stays frozen.
	wantBalance(t, lg, walletID, 10000, 1000)
}
