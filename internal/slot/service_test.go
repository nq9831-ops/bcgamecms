package slot

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"bcgame/internal/game"
	"bcgame/internal/gamecatalog"
	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	slotTestSchema       = "slot_test"
	slotLedgerTestSchema = "public_slot_test"
)

func slotTestDatabaseURL(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("TEST_DATABASE_URL is required; use the isolated bcgame_test_perf database")
	}
	return dsn
}

type testEnv struct {
	pool       *pgxpool.Pool
	ledgerPool *pgxpool.Pool
	service    *Service
	games      *game.Store
	ledger     *ledger.Store
}

func setupSlot(t *testing.T, random io.Reader) *testEnv {
	t.Helper()
	ctx := context.Background()
	pool := openSlotTestPool(t, slotTestSchema)
	lp := openSlotTestPool(t, slotLedgerTestSchema)
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS slot_test CASCADE; CREATE SCHEMA slot_test;"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"001_init.sql", "002_settlements.sql", "003_tables.sql", "004_active_round_unique.sql", "005_table_names.sql", "006_recon_indexes.sql", "007_game_catalog.sql", "009_slots.sql", "012_normalize_sicbo_game_id.sql"} {
		runSlotMigration(t, pool, "../../db/game/migrations/"+name)
	}
	if _, err := lp.Exec(ctx, "DROP SCHEMA IF EXISTS public_slot_test CASCADE; CREATE SCHEMA public_slot_test;"); err != nil {
		t.Fatal(err)
	}
	runSlotMigration(t, lp, "../../db/ledger/migrations/001_init.sql")
	if _, err := lp.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1','slot test','CNY')`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close(); lp.Close() })
	catalog, err := gamecatalog.NewStore(pool, gamecatalog.Config{Schema: "slot_test"})
	if err != nil {
		t.Fatal(err)
	}
	env := &testEnv{pool: pool, ledgerPool: lp, games: game.NewStore(pool, catalog), ledger: ledger.NewStore(lp)}
	env.service = NewService(pool, env.games, env.ledger, WithRandom(random))
	t.Cleanup(env.service.Close)
	return env
}

func openSlotTestPool(t *testing.T, schema string) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(slotTestDatabaseURL(t))
	if err != nil {
		t.Fatalf("parse postgres config: %v", err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("postgres unavailable: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		pool.Close()
		t.Fatalf("postgres unreachable: %v", err)
	}
	return pool
}

func runSlotMigration(t *testing.T, pool *pgxpool.Pool, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read migration %s: %v", path, err)
	}
	if _, err := pool.Exec(context.Background(), string(raw)); err != nil {
		t.Fatalf("apply migration %s: %v", path, err)
	}
}

func (e *testEnv) saveDefault(t *testing.T, gameID string) VersionedConfig {
	t.Helper()
	cfg, err := DefaultConfig(gameID)
	if err != nil {
		t.Fatal(err)
	}
	versioned, err := e.service.SaveConfig(context.Background(), "t1", cfg)
	if err != nil {
		t.Fatalf("save default config: %v", err)
	}
	return versioned
}

func (e *testEnv) seedSpin(t *testing.T, gameID string) int64 {
	t.Helper()
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `
		INSERT INTO game_tables (id, tenant_id, game_id, currency, min_bet_minor, max_bet_minor, status, odds_config)
		VALUES ('table-slot', 't1', $1, 'CNY', 1, 1000000000, 1, '{}'::jsonb)`, gameID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `
		INSERT INTO rounds (id, tenant_id, table_id, kind, round_no, status, lock_at)
		VALUES ('round-slot', 't1', 'table-slot', 1, 1, 2, now() + interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	walletID, err := e.ledger.CreateAccount(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	transit, err := e.ledger.EnsurePlatformAccount(ctx, "t1", "CHANNEL_IN_TRANSIT", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.ledger.Post(ctx, ledger.PostParams{
		TenantID: "t1", JournalNo: "seed:u1", BizType: "adjust", BizRef: "u1", Currency: "CNY",
		OperatorType: 1, OperatorID: "test",
		Entries: []ledger.Entry{
			{AccountID: transit, Bucket: 1, Direction: "D", Amount: 1_000_000},
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: 1_000_000},
		},
	}); err != nil {
		t.Fatal(err)
	}
	return walletID
}

func (e *testEnv) spinRequest(key string) SpinRequest {
	return SpinRequest{
		TenantID: "t1", UserID: "u1", RoundID: "round-slot", GameID: FruitMachineGameID,
		TableID: "table-slot", Currency: "CNY", Stake: 10_000, IdempotencyKey: key,
	}
}

func (e *testEnv) mustSpin(t *testing.T, key string) Spin {
	t.Helper()
	spin, err := e.service.Spin(context.Background(), e.spinRequest(key))
	if err != nil {
		t.Fatalf("spin %s: %v", key, err)
	}
	return spin
}

// acceptSlotBetWithoutSpin reproduces the crash window after PlaceBet commits
// and before the slot service can create its pending row.
func (e *testEnv) acceptSlotBetWithoutSpin(t *testing.T, odds, key string) string {
	t.Helper()
	betID, err := e.games.PlaceBet(context.Background(), e.ledger, "t1", "u1", "round-slot",
		FruitMachineGameID, "table-slot", "CNY", 10_000, odds, "slot.spin", FruitMachineGameID, key)
	if err != nil {
		t.Fatalf("accept slot bet %s: %v", key, err)
	}
	if got := slotCount(t, e, `SELECT count(*) FROM slot_spins WHERE bet_id = $1`, betID); got != 0 {
		t.Fatalf("crash-window bet %s already has %d slot rows", betID, got)
	}
	return betID
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func TestSpinGeneratesOnlyAfterBetAcceptanceAndSealsResult(t *testing.T) {
	var env *testEnv
	var once sync.Once
	random := readerFunc(func(p []byte) (int, error) {
		once.Do(func() {
			ctx := context.Background()
			var accepted int
			if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM bets WHERE status = 2`).Scan(&accepted); err != nil || accepted != 1 {
				t.Errorf("at CSPRNG call accepted bets = %d, err = %v", accepted, err)
			}
			var pending int
			if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM slot_spins WHERE status = 1 AND result_hash IS NULL`).Scan(&pending); err != nil || pending != 1 {
				t.Errorf("at CSPRNG call pending unsealed spins = %d, err = %v", pending, err)
			}
		})
		return rand.Read(p)
	})
	env = setupSlot(t, random)
	env.saveDefault(t, FruitMachineGameID)
	env.seedSpin(t, FruitMachineGameID)

	started := make(chan struct{})
	release := make(chan struct{})
	blocking := readerFunc(func(p []byte) (int, error) {
		select {
		case <-started:
		default:
			close(started)
		}
		<-release
		return rand.Read(p)
	})
	env.service = NewService(env.pool, env.games, env.ledger, WithRandom(blocking))
	t.Cleanup(env.service.Close)
	done := make(chan error, 1)
	var spin Spin
	go func() {
		var err error
		spin, err = env.service.Spin(context.Background(), env.spinRequest("accept-before-rng"))
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("CSPRNG was not called")
	}
	if _, err := env.service.GetSpin(context.Background(), "t1", "", "u1"); !errors.Is(err, ErrSpinNotFound) {
		t.Fatalf("empty id error = %v", err)
	}
	var spinID string
	if err := env.pool.QueryRow(context.Background(), `SELECT id FROM slot_spins`).Scan(&spinID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.GetSpin(context.Background(), "t1", spinID, "u1"); !errors.Is(err, ErrResultNotReady) {
		t.Fatalf("pending result must not be previewable, got %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if spin.ResultHash == "" || spin.Status != SpinStatusSettled {
		t.Fatalf("spin not sealed and settled: %+v", spin)
	}
	if len(spin.Grid) != 3 || len(spin.Grid[0]) != 3 {
		t.Fatalf("grid = %+v, want 3x3", spin.Grid)
	}
}

func TestSpinAndPayoutAreIdempotentUnderConcurrency(t *testing.T) {
	env := setupSlot(t, rand.Reader)
	env.saveDefault(t, FruitMachineGameID)
	walletID := env.seedSpin(t, FruitMachineGameID)
	const workers = 8
	results := make(chan Spin, workers)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			spin, err := env.service.Spin(context.Background(), env.spinRequest("same-key"))
			results <- spin
			errs <- err
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent spin: %v", err)
		}
	}
	var first Spin
	count := 0
	for spin := range results {
		if count == 0 {
			first = spin
		} else if !reflect.DeepEqual(spin, first) {
			t.Fatalf("concurrent replay differs: %+v vs %+v", spin, first)
		}
		count++
	}
	if count != workers {
		t.Fatalf("results = %d, want %d", count, workers)
	}
	if n := slotCount(t, env, `SELECT count(*) FROM bets`); n != 1 {
		t.Fatalf("bets = %d, want 1", n)
	}
	if n := slotCount(t, env, `SELECT count(*) FROM slot_spins`); n != 1 {
		t.Fatalf("spins = %d, want 1", n)
	}
	var settlementJournals int
	if err := env.ledgerPool.QueryRow(context.Background(), `SELECT count(*) FROM ledger_idempotency WHERE journal_no LIKE 'settle:%'`).Scan(&settlementJournals); err != nil {
		t.Fatal(err)
	}
	if settlementJournals != 1 {
		t.Fatalf("settlement journals = %d, want 1", settlementJournals)
	}
	available, frozen, _, _, err := env.ledger.GetBalance(context.Background(), walletID)
	if err != nil {
		t.Fatal(err)
	}
	if frozen != 0 || available != 1_000_000-10_000+first.PayoutMinor {
		t.Fatalf("balance = %d/%d, payout %d", available, frozen, first.PayoutMinor)
	}
}

func TestSealedResultAndRuleVersionsAreImmutable(t *testing.T) {
	env := setupSlot(t, rand.Reader)
	v1 := env.saveDefault(t, FruitMachineGameID)
	env.seedSpin(t, FruitMachineGameID)
	spin := env.mustSpin(t, "version-1")
	if spin.RuleVersion != v1.Version {
		t.Fatalf("rule version = %d, want %d", spin.RuleVersion, v1.Version)
	}
	if v1.Config.StakeUnitMinor != 10_000 {
		t.Fatalf("default stake unit = %d, want 10000", v1.Config.StakeUnitMinor)
	}
	if _, err := env.pool.Exec(context.Background(), `UPDATE slot_spins SET payout_minor = payout_minor + 1 WHERE id = $1`, spin.ID); err == nil {
		t.Fatal("sealed payout update must fail")
	}
	if _, err := env.pool.Exec(context.Background(), `UPDATE slot_spins SET grid = '[]'::jsonb WHERE id = $1`, spin.ID); err == nil {
		t.Fatal("sealed grid update must fail")
	}
	if _, err := env.pool.Exec(context.Background(), `DELETE FROM slot_spins WHERE id = $1`, spin.ID); err == nil {
		t.Fatal("sealed spin delete must fail")
	}
	if _, err := env.pool.Exec(context.Background(), `UPDATE slot_configs SET target_rtp_bps = 9700 WHERE id = $1`, v1.ID); err == nil {
		t.Fatal("config version update must fail")
	}
	if _, err := env.pool.Exec(context.Background(), `DELETE FROM slot_configs WHERE id = $1`, v1.ID); err == nil {
		t.Fatal("config version delete must fail")
	}

	cfg, _ := DefaultConfig(FruitMachineGameID)
	cfg.PrizePoolMinor++
	v2, err := env.service.SaveConfig(context.Background(), "t1", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if v2.Version != v1.Version+1 {
		t.Fatalf("versions = %d then %d", v1.Version, v2.Version)
	}
	spin2 := env.mustSpin(t, "version-2")
	if spin2.RuleVersion != v2.Version {
		t.Fatalf("new spin rule version = %d, want %d", spin2.RuleVersion, v2.Version)
	}
	var historical int64
	if err := env.pool.QueryRow(context.Background(), `SELECT rule_version FROM slot_spins WHERE id = $1`, spin.ID).Scan(&historical); err != nil {
		t.Fatal(err)
	}
	if historical != v1.Version {
		t.Fatalf("historical rule version changed to %d", historical)
	}
	pinned, err := env.service.ConfigVersion(context.Background(), "t1", FruitMachineGameID, historical)
	if err != nil {
		t.Fatal(err)
	}
	if pinned.Config.StakeUnitMinor != 10_000 || pinned.ConfigHash != v1.ConfigHash {
		t.Fatalf("historical stake unit/config hash changed: %+v", pinned)
	}
}

func TestRNGFailureLeavesRetryablePendingSpin(t *testing.T) {
	env := setupSlot(t, rand.Reader)
	env.saveDefault(t, FruitMachineGameID)
	walletID := env.seedSpin(t, FruitMachineGameID)
	broken := NewService(env.pool, env.games, env.ledger, WithRandom(readerFunc(func([]byte) (int, error) {
		return 0, errors.New("csprng unavailable")
	})))
	t.Cleanup(broken.Close)
	if _, err := broken.Spin(context.Background(), env.spinRequest("rng-retry")); err == nil {
		t.Fatal("spin must fail when CSPRNG fails")
	}
	if n := slotCount(t, env, `SELECT count(*) FROM bets WHERE status = 2`); n != 1 {
		t.Fatalf("accepted bets = %d, want 1", n)
	}
	if n := slotCount(t, env, `SELECT count(*) FROM slot_spins WHERE status = 1 AND result_hash IS NULL`); n != 1 {
		t.Fatalf("pending unsealed spins = %d, want 1", n)
	}
	spin := env.mustSpin(t, "rng-retry")
	if spin.ResultHash == "" || spin.Status != SpinStatusSettled {
		t.Fatalf("retry did not seal and settle: %+v", spin)
	}
	available, frozen, _, _, err := env.ledger.GetBalance(context.Background(), walletID)
	if err != nil {
		t.Fatal(err)
	}
	if frozen != 0 || available != 990_000+spin.PayoutMinor {
		t.Fatalf("balance after retry = %d/%d", available, frozen)
	}
}

func TestRecoverPendingSpinAfterCrashSerializesWithClientRetry(t *testing.T) {
	env := setupSlot(t, rand.Reader)
	env.saveDefault(t, FruitMachineGameID)
	walletID := env.seedSpin(t, FruitMachineGameID)
	broken := NewService(env.pool, env.games, env.ledger, WithRandom(readerFunc(func([]byte) (int, error) {
		return 0, errors.New("simulated process crash before CSPRNG")
	})))
	t.Cleanup(broken.Close)
	req := env.spinRequest("recover-crash")
	if _, err := broken.Spin(context.Background(), req); err == nil {
		t.Fatal("broken CSPRNG must leave a pending spin")
	}
	var spinID string
	if err := env.pool.QueryRow(context.Background(), `SELECT id FROM slot_spins WHERE status = $1`, SpinStatusPending).Scan(&spinID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.GetSpin(context.Background(), "t1", spinID, "u1"); !errors.Is(err, ErrResultNotReady) {
		t.Fatalf("crashed pending spin must remain hidden, got %v", err)
	}

	// Exactly one grid's worth of randomness: duplicate generation fails rather
	// than being hidden by the conditional seal update. The first recovery worker
	// pauses inside CSPRNG so client retries definitely race a locked pending row.
	backingRandom := bytes.NewReader(bytes.Repeat([]byte{0xff}, 72))
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce, releaseOnce sync.Once
	releaseRandom := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseRandom()
	random := readerFunc(func(p []byte) (int, error) {
		startOnce.Do(func() { close(started) })
		<-release
		return backingRandom.Read(p)
	})
	recovery := NewService(env.pool, env.games, env.ledger, WithRandom(random))
	t.Cleanup(recovery.Close)
	type pendingSpinRecoverer interface {
		RecoverPendingSpins(context.Context, int) (int, error)
	}
	recoverer, ok := any(recovery).(pendingSpinRecoverer)
	if !ok {
		t.Fatal("slot service has no pending-spin recovery method")
	}
	const workers = 4
	results := make(chan Spin, workers)
	errs := make(chan error, workers*2+1)
	recovered := make(chan int, workers+1)
	var wg sync.WaitGroup
	startRecovery := func() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := recoverer.RecoverPendingSpins(context.Background(), 10)
			recovered <- n
			errs <- err
		}()
	}
	startRecovery()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("recovery worker did not reach CSPRNG")
	}
	for i := 0; i < workers; i++ {
		startRecovery()
		wg.Add(1)
		go func() {
			defer wg.Done()
			spin, err := env.service.Spin(context.Background(), req)
			results <- spin
			errs <- err
		}()
	}
	releaseRandom()
	wg.Wait()
	close(results)
	close(errs)
	close(recovered)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent recovery/retry: %v", err)
		}
	}
	totalRecovered := 0
	for n := range recovered {
		totalRecovered += n
	}
	if totalRecovered == 0 {
		t.Fatal("recovery reported no completed pending spins")
	}
	var first Spin
	count := 0
	for spin := range results {
		if count == 0 {
			first = spin
		} else if !reflect.DeepEqual(spin, first) {
			t.Fatalf("recovery and retry disagree: %+v vs %+v", first, spin)
		}
		count++
	}
	if count != workers || first.Status != SpinStatusSettled || first.ResultHash == "" {
		t.Fatalf("recovered spins = %d, result = %+v", count, first)
	}
	if backingRandom.Len() != 0 {
		t.Fatalf("CSPRNG consumed %d extra bytes", backingRandom.Len())
	}
	if first.PayoutMinor != 730_083 {
		t.Fatalf("three berry-crown lines payout = %d, want 730083", first.PayoutMinor)
	}
	if n := slotCount(t, env, `SELECT count(*) FROM bets`); n != 1 {
		t.Fatalf("bets = %d, want 1", n)
	}
	if n := slotCount(t, env, `SELECT count(*) FROM slot_spins`); n != 1 {
		t.Fatalf("spins = %d, want 1", n)
	}
	var journals int
	if err := env.ledgerPool.QueryRow(context.Background(), `SELECT count(*) FROM ledger_idempotency WHERE journal_no LIKE 'settle:%'`).Scan(&journals); err != nil {
		t.Fatal(err)
	}
	if journals != 1 {
		t.Fatalf("settlement journals = %d, want 1", journals)
	}
	available, frozen, _, _, err := env.ledger.GetBalance(context.Background(), walletID)
	if err != nil {
		t.Fatal(err)
	}
	if frozen != 0 || available != 1_000_000-10_000+first.PayoutMinor {
		t.Fatalf("balance after recovery = %d/%d, payout %d", available, frozen, first.PayoutMinor)
	}
}

func TestRecoverAcceptedBetWithoutSlotSpinUsesPinnedVersion(t *testing.T) {
	env := setupSlot(t, rand.Reader)
	v1 := env.saveDefault(t, FruitMachineGameID)
	walletID := env.seedSpin(t, FruitMachineGameID)
	betID := env.acceptSlotBetWithoutSpin(t, fmt.Sprintf("slot:%d", v1.Version), "recover-missing-slot")

	cfg, _ := DefaultConfig(FruitMachineGameID)
	cfg.PrizePoolMinor++
	v2, err := env.service.SaveConfig(context.Background(), "t1", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if v2.Version != v1.Version+1 {
		t.Fatalf("rule versions = %d then %d", v1.Version, v2.Version)
	}

	// Exactly one result's worth of randomness also proves replay never rerolls.
	recovery := NewService(env.pool, env.games, env.ledger, WithRandom(bytes.NewReader(bytes.Repeat([]byte{0xff}, 72))))
	t.Cleanup(recovery.Close)
	n, err := recovery.RecoverPendingSpins(context.Background(), 10)
	if err != nil || n != 1 {
		t.Fatalf("missing-slot recovery = %d, %v; want 1, nil", n, err)
	}
	var spinID string
	if err := env.pool.QueryRow(context.Background(), `SELECT id FROM slot_spins WHERE bet_id = $1`, betID).Scan(&spinID); err != nil {
		t.Fatal(err)
	}
	spin, err := recovery.GetSpin(context.Background(), "t1", spinID, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if spin.Status != SpinStatusSettled || spin.RuleVersion != v1.Version || spin.ConfigID != v1.ID {
		t.Fatalf("recovered missing slot did not use pinned v1: %+v", spin)
	}
	if spin.PayoutMinor != 730_083 || spin.ResultHash == "" {
		t.Fatalf("recovered result = %+v", spin)
	}
	if n, err := recovery.RecoverPendingSpins(context.Background(), 10); err != nil || n != 0 {
		t.Fatalf("missing-slot replay = %d, %v; want 0, nil", n, err)
	}
	if got := slotCount(t, env, `SELECT count(*) FROM slot_spins WHERE bet_id = $1`, betID); got != 1 {
		t.Fatalf("slot rows after replay = %d, want 1", got)
	}
	var journals int
	if err := env.ledgerPool.QueryRow(context.Background(), `SELECT count(*) FROM ledger_idempotency WHERE journal_no = $1`, "settle:"+betID).Scan(&journals); err != nil {
		t.Fatal(err)
	}
	if journals != 1 {
		t.Fatalf("settlement journals = %d, want 1", journals)
	}
	available, frozen, _, _, err := env.ledger.GetBalance(context.Background(), walletID)
	if err != nil {
		t.Fatal(err)
	}
	if frozen != 0 || available != 990_000+spin.PayoutMinor {
		t.Fatalf("balance after missing-slot recovery = %d/%d", available, frozen)
	}
}

func TestRecoverSealedSpinSettlesWithoutChangingResult(t *testing.T) {
	env := setupSlot(t, rand.Reader)
	env.saveDefault(t, FruitMachineGameID)
	walletID := env.seedSpin(t, FruitMachineGameID)
	revenueID, err := env.ledger.EnsurePlatformAccount(context.Background(), "t1", "PLATFORM_REVENUE", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := env.ledgerPool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin(context.Background())
	if err != nil {
		conn.Release()
		t.Fatal(err)
	}
	if _, err := tx.Exec(context.Background(), `SELECT id FROM ledger_accounts WHERE id = $1 FOR UPDATE`, revenueID); err != nil {
		_ = tx.Rollback(context.Background())
		conn.Release()
		t.Fatal(err)
	}
	var releaseOnce sync.Once
	releaseLedger := func() {
		releaseOnce.Do(func() {
			_ = tx.Rollback(context.Background())
			conn.Release()
		})
	}
	defer releaseLedger()

	spinCtx, cancelSpin := context.WithCancel(context.Background())
	defer cancelSpin()
	done := make(chan error, 1)
	go func() {
		_, err := env.service.Spin(spinCtx, env.spinRequest("recover-sealed"))
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	var sealed Spin
	for {
		var spinID string
		err = env.pool.QueryRow(context.Background(), `
			SELECT s.id FROM slot_spins s JOIN bet_idempotency bi ON bi.bet_id = s.bet_id
			WHERE bi.tenant_id = 't1' AND bi.idempotency_key = 'recover-sealed'`).Scan(&spinID)
		if err == nil {
			sealed, err = env.service.loadSpin(context.Background(), "t1", spinID)
			if err == nil && sealed.Status == SpinStatusSealed {
				break
			}
		}
		if time.Now().After(deadline) {
			releaseLedger()
			t.Fatalf("timed out waiting for sealed spin, status=%+v err=%v", sealed, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := env.service.GetSpin(context.Background(), "t1", sealed.ID, "u1"); err != nil {
		t.Fatalf("sealed result must remain player-visible: %v", err)
	}
	// Cancel at the real PostgreSQL settlement block, then release the ledger
	// lock. This leaves an accepted bet and an unpaid sealed slot row.
	cancelSpin()
	releaseLedger()
	if err := <-done; err == nil {
		t.Fatal("canceled settlement must fail")
	}
	if status := slotCount(t, env, `SELECT count(*) FROM bets WHERE id = $1 AND status = $2`, sealed.BetID, game.BetStatusAccepted); status != 1 {
		t.Fatalf("accepted bets after crash = %d, want 1", status)
	}

	n, err := env.service.RecoverPendingSpins(context.Background(), 10)
	if err != nil || n != 1 {
		t.Fatalf("sealed recovery = %d, %v; want 1, nil", n, err)
	}
	settled, err := env.service.GetSpin(context.Background(), "t1", sealed.ID, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if settled.Status != SpinStatusSettled || settled.PayoutMinor != sealed.PayoutMinor || settled.ResultHash != sealed.ResultHash ||
		!reflect.DeepEqual(settled.Grid, sealed.Grid) || !reflect.DeepEqual(settled.Lines, sealed.Lines) || !sealed.SealedAt.Equal(*settled.SealedAt) {
		t.Fatalf("sealed result changed during recovery: before=%+v after=%+v", sealed, settled)
	}
	if n, err := env.service.RecoverPendingSpins(context.Background(), 10); err != nil || n != 0 {
		t.Fatalf("sealed replay = %d, %v; want 0, nil", n, err)
	}
	var journals int
	if err := env.ledgerPool.QueryRow(context.Background(), `SELECT count(*) FROM ledger_idempotency WHERE journal_no = $1`, "settle:"+sealed.BetID).Scan(&journals); err != nil {
		t.Fatal(err)
	}
	if journals != 1 {
		t.Fatalf("settlement journals after replay = %d, want 1", journals)
	}
	available, frozen, _, _, err := env.ledger.GetBalance(context.Background(), walletID)
	if err != nil {
		t.Fatal(err)
	}
	if frozen != 0 || available != 990_000+sealed.PayoutMinor {
		t.Fatalf("balance after sealed recovery = %d/%d", available, frozen)
	}
}

func TestRecoverSealedSpinAfterBetSettlementCommit(t *testing.T) {
	env := setupSlot(t, rand.Reader)
	env.saveDefault(t, FruitMachineGameID)
	walletID := env.seedSpin(t, FruitMachineGameID)
	ctx := context.Background()
	// Fail only the final slot status flip, after game.Store has committed the
	// bet settlement and its ledger journal in the other schema.
	if _, err := env.pool.Exec(ctx, `
		CREATE FUNCTION fail_slot_settled() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.status = 3 THEN
				RAISE EXCEPTION 'simulated crash after bet settlement commit';
			END IF;
			RETURN NEW;
		END;
		$$;
		CREATE TRIGGER trg_fail_slot_settled BEFORE UPDATE ON slot_spins
		FOR EACH ROW WHEN (NEW.status = 3) EXECUTE FUNCTION fail_slot_settled();`); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.Spin(ctx, env.spinRequest("recover-after-bet-commit")); err == nil {
		t.Fatal("final slot status flip must fail")
	}
	var sealed Spin
	if err := env.pool.QueryRow(ctx, `
		SELECT s.id, s.bet_id, s.payout_minor, s.result_hash FROM slot_spins s
		JOIN bet_idempotency bi ON bi.bet_id = s.bet_id
		WHERE bi.idempotency_key = 'recover-after-bet-commit' AND s.status = $1`,
		SpinStatusSealed).Scan(&sealed.ID, &sealed.BetID, &sealed.PayoutMinor, &sealed.ResultHash); err != nil {
		t.Fatal(err)
	}
	if status := slotCount(t, env, `SELECT count(*) FROM bets WHERE id = $1 AND status = $2`, sealed.BetID, game.BetStatusSettled); status != 1 {
		t.Fatalf("settled bets before slot recovery = %d, want 1", status)
	}
	if _, err := env.pool.Exec(ctx, `DROP TRIGGER trg_fail_slot_settled ON slot_spins; DROP FUNCTION fail_slot_settled();`); err != nil {
		t.Fatal(err)
	}

	n, err := env.service.RecoverPendingSpins(ctx, 10)
	if err != nil || n != 1 {
		t.Fatalf("post-bet-commit recovery = %d, %v; want 1, nil", n, err)
	}
	settled, err := env.service.GetSpin(ctx, "t1", sealed.ID, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if settled.Status != SpinStatusSettled || settled.PayoutMinor != sealed.PayoutMinor || settled.ResultHash != sealed.ResultHash {
		t.Fatalf("post-bet-commit result changed: %+v", settled)
	}
	if n, err := env.service.RecoverPendingSpins(ctx, 10); err != nil || n != 0 {
		t.Fatalf("post-bet-commit replay = %d, %v; want 0, nil", n, err)
	}
	var journals int
	if err := env.ledgerPool.QueryRow(ctx, `SELECT count(*) FROM ledger_idempotency WHERE journal_no = $1`, "settle:"+sealed.BetID).Scan(&journals); err != nil {
		t.Fatal(err)
	}
	if journals != 1 {
		t.Fatalf("settlement journals = %d, want 1", journals)
	}
	available, frozen, _, _, err := env.ledger.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatal(err)
	}
	if frozen != 0 || available != 990_000+sealed.PayoutMinor {
		t.Fatalf("balance after post-bet-commit recovery = %d/%d", available, frozen)
	}
}

func TestRecoverPendingSpinsContinuesAfterCandidateFailure(t *testing.T) {
	env := setupSlot(t, rand.Reader)
	env.saveDefault(t, FruitMachineGameID)
	env.seedSpin(t, FruitMachineGameID)
	env.acceptSlotBetWithoutSpin(t, "slot:broken", "recover-bad-candidate")
	broken := NewService(env.pool, env.games, env.ledger, WithRandom(readerFunc(func([]byte) (int, error) {
		return 0, errors.New("simulated crash")
	})))
	t.Cleanup(broken.Close)
	if _, err := broken.Spin(context.Background(), env.spinRequest("recover-good-candidate")); err == nil {
		t.Fatal("broken CSPRNG must leave a pending spin")
	}
	recovery := NewService(env.pool, env.games, env.ledger, WithRandom(bytes.NewReader(bytes.Repeat([]byte{0xff}, 72))))
	t.Cleanup(recovery.Close)
	n, err := recovery.RecoverPendingSpins(context.Background(), 10)
	if err == nil || n != 1 {
		t.Fatalf("mixed recovery = %d, %v; want 1 and candidate error", n, err)
	}
	if got := slotCount(t, env, `SELECT count(*) FROM slot_spins WHERE status = $1 AND payout_minor = 730083`, SpinStatusSettled); got != 1 {
		t.Fatalf("settled good candidates = %d, want 1", got)
	}
	if got := slotCount(t, env, `SELECT count(*) FROM slot_spins WHERE bet_id IN (SELECT bet_id FROM bet_idempotency WHERE idempotency_key = 'recover-bad-candidate')`); got != 0 {
		t.Fatalf("malformed candidate created %d slot rows", got)
	}
}

func TestRecoverPendingSpinsHonorsBatchLimit(t *testing.T) {
	env := setupSlot(t, rand.Reader)
	v1 := env.saveDefault(t, FruitMachineGameID)
	env.seedSpin(t, FruitMachineGameID)
	env.acceptSlotBetWithoutSpin(t, fmt.Sprintf("slot:%d", v1.Version), "recover-limit-missing")
	broken := NewService(env.pool, env.games, env.ledger, WithRandom(readerFunc(func([]byte) (int, error) {
		return 0, errors.New("simulated crash")
	})))
	t.Cleanup(broken.Close)
	for _, key := range []string{"recover-limit-1", "recover-limit-2"} {
		if _, err := broken.Spin(context.Background(), env.spinRequest(key)); err == nil {
			t.Fatalf("spin %s must remain pending after CSPRNG failure", key)
		}
	}
	recovery := NewService(env.pool, env.games, env.ledger, WithRandom(bytes.NewReader(bytes.Repeat([]byte{0xff}, 216))))
	t.Cleanup(recovery.Close)
	for batch := 1; batch <= 3; batch++ {
		n, err := recovery.RecoverPendingSpins(context.Background(), 1)
		if err != nil || n != 1 {
			t.Fatalf("recovery batch %d = %d, %v; want 1, nil", batch, n, err)
		}
		remaining := slotCount(t, env, `
			SELECT count(*) FROM bets b JOIN bet_idempotency bi ON bi.bet_id = b.id
			LEFT JOIN slot_spins s ON s.bet_id = b.id
			WHERE b.status = $1 AND b.odds_snapshot->>'bet_type' = 'slot.spin'
			  AND (s.bet_id IS NULL OR s.status IN ($2,$3))`, game.BetStatusAccepted, SpinStatusPending, SpinStatusSealed)
		if remaining != 3-batch {
			t.Fatalf("after batch %d incomplete = %d, want %d", batch, remaining, 3-batch)
		}
	}
	if n, err := recovery.RecoverPendingSpins(context.Background(), 1); err != nil || n != 0 {
		t.Fatalf("empty recovery = %d, %v; want 0, nil", n, err)
	}
	if settled := slotCount(t, env, `SELECT count(*) FROM slot_spins WHERE status = $1 AND payout_minor = 730083`, SpinStatusSettled); settled != 3 {
		t.Fatalf("exactly settled spins = %d, want 3", settled)
	}
}

func TestSealedSpinResumesSettlementAfterLedgerOutage(t *testing.T) {
	env := setupSlot(t, rand.Reader)
	env.saveDefault(t, FruitMachineGameID)
	env.seedSpin(t, FruitMachineGameID)
	revenueID, err := env.ledger.EnsurePlatformAccount(context.Background(), "t1", "PLATFORM_REVENUE", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := env.ledgerPool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var releaseOnce sync.Once
	releaseLedger := func() {
		releaseOnce.Do(func() {
			_ = tx.Rollback(context.Background())
			conn.Release()
		})
	}
	defer releaseLedger()
	if _, err := tx.Exec(context.Background(), `SELECT id FROM ledger_accounts WHERE id = $1 FOR UPDATE`, revenueID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	var spin Spin
	go func() {
		spin, err = env.service.Spin(context.Background(), env.spinRequest("ledger-retry"))
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var current int
		if err := env.pool.QueryRow(context.Background(), `SELECT status FROM slot_spins`).Scan(&current); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				if time.Now().After(deadline) {
					t.Fatal("timed out waiting for a pending spin row")
				}
				time.Sleep(10 * time.Millisecond)
				continue
			}
			t.Fatal(err)
		}
		if current == SpinStatusSealed {
			break
		}
		if current == SpinStatusSettled {
			t.Fatal("spin settled despite the locked ledger revenue account")
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for the result to be sealed before settlement")
		}
		time.Sleep(10 * time.Millisecond)
	}
	releaseLedger()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if spin.Status != SpinStatusSettled {
		t.Fatalf("status after ledger recovery = %d", spin.Status)
	}
}

func TestDisabledConfigStopsNewSpinsButNotHistoricalReplay(t *testing.T) {
	env := setupSlot(t, rand.Reader)
	v1 := env.saveDefault(t, FruitMachineGameID)
	env.seedSpin(t, FruitMachineGameID)
	spin := env.mustSpin(t, "before-disable")
	cfg, _ := DefaultConfig(FruitMachineGameID)
	cfg.Enabled = false
	v2, err := env.service.SaveConfig(context.Background(), "t1", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if v2.Version != v1.Version+1 {
		t.Fatalf("version = %d", v2.Version)
	}
	if _, err := env.service.Spin(context.Background(), env.spinRequest("after-disable")); !errors.Is(err, ErrConfigDisabled) {
		t.Fatalf("disabled spin error = %v", err)
	}
	if n := slotCount(t, env, `SELECT count(*) FROM bets`); n != 1 {
		t.Fatalf("bets after disabled spin = %d, want 1", n)
	}
	replayed, err := env.service.Spin(context.Background(), env.spinRequest("before-disable"))
	if err != nil || replayed.ID != spin.ID {
		t.Fatalf("historical replay = %+v, %v", replayed, err)
	}
}

func TestSaveConfigMarksInvalidRequest(t *testing.T) {
	cfg, err := DefaultConfig(FruitMachineGameID)
	if err != nil {
		t.Fatal(err)
	}
	cfg.TargetRTPBps = 9500
	service := &Service{}
	if _, err := service.SaveConfig(context.Background(), "t1", cfg); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("invalid config error = %v, want ErrInvalidRequest", err)
	}
}

func TestSpinMarksInvalidRequest(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*SpinRequest)
	}{
		{"unsupported game", func(r *SpinRequest) { r.GameID = "other" }},
		{"missing round", func(r *SpinRequest) { r.RoundID = "" }},
		{"non-positive stake", func(r *SpinRequest) { r.Stake = 0 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := SpinRequest{
				TenantID: "t1", UserID: "u1", RoundID: "round", GameID: FruitMachineGameID,
				TableID: "table", Currency: "CNY", Stake: 10_000, IdempotencyKey: "key",
			}
			tt.mutate(&req)
			service := &Service{}
			if _, err := service.Spin(context.Background(), req); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("invalid spin error = %v, want ErrInvalidRequest", err)
			}
		})
	}
}

func TestSpinRejectsStakeOutsideVersionedGranularityBeforeAcceptance(t *testing.T) {
	env := setupSlot(t, rand.Reader)
	env.saveDefault(t, FruitMachineGameID)
	env.seedSpin(t, FruitMachineGameID)
	for _, stake := range []int64{1, 9_999, 10_001, 15_000} {
		req := env.spinRequest("invalid-stake")
		req.Stake = stake
		if _, err := env.service.Spin(context.Background(), req); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("stake %d error = %v, want ErrInvalidRequest", stake, err)
		}
	}
	if n := slotCount(t, env, `SELECT count(*) FROM bets`); n != 0 {
		t.Fatalf("rejected stakes created %d bets", n)
	}
	if n := slotCount(t, env, `SELECT count(*) FROM slot_spins`); n != 0 {
		t.Fatalf("rejected stakes created %d spins", n)
	}
}

func TestMahjongUsesSharedEngineWithOriginalSymbolSet(t *testing.T) {
	env := setupSlot(t, rand.Reader)
	cfg := env.saveDefault(t, MahjongGameID)
	env.seedSpin(t, MahjongGameID)
	req := env.spinRequest("mahjong-shared-engine")
	req.GameID = MahjongGameID
	spin, err := env.service.Spin(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if spin.RuleVersion != cfg.Version || spin.Status != SpinStatusSettled || spin.ResultHash == "" {
		t.Fatalf("mahjong spin = %+v", spin)
	}
	allowed := map[string]bool{}
	for _, symbol := range cfg.Symbols {
		allowed[symbol.ID] = true
	}
	for _, row := range spin.Grid {
		for _, symbol := range row {
			if !allowed[symbol] {
				t.Fatalf("mahjong grid contains foreign symbol %q", symbol)
			}
		}
	}
}

func TestSpinRejectsSameKeyWithDifferentRoundAfterSettlement(t *testing.T) {
	env := setupSlot(t, rand.Reader)
	env.saveDefault(t, FruitMachineGameID)
	env.seedSpin(t, FruitMachineGameID)
	spin := env.mustSpin(t, "round-conflict")
	req := env.spinRequest("round-conflict")
	req.RoundID = "different-round"
	if _, err := env.service.Spin(context.Background(), req); err == nil {
		t.Fatal("same idempotency key with a different round must be rejected")
	}
	if got := slotCount(t, env, `SELECT count(*) FROM slot_spins WHERE id = $1`, spin.ID); got != 1 {
		t.Fatalf("original spin rows = %d, want 1", got)
	}
}

func TestStatsReportActualRTPAndHitRate(t *testing.T) {
	env := setupSlot(t, rand.Reader)
	env.saveDefault(t, FruitMachineGameID)
	env.seedSpin(t, FruitMachineGameID)
	first := env.mustSpin(t, "stats-1")
	second := env.mustSpin(t, "stats-2")
	stats, err := env.service.Stats(context.Background(), "t1", FruitMachineGameID)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Spins != 2 || stats.StakeMinor != 20_000 || stats.PayoutMinor != first.PayoutMinor+second.PayoutMinor {
		t.Fatalf("stats = %+v", stats)
	}
	wantRTP := float64(stats.PayoutMinor) / float64(stats.StakeMinor)
	if stats.ActualRTP != wantRTP {
		t.Fatalf("actual RTP = %f, want %f", stats.ActualRTP, wantRTP)
	}
}

func slotCount(t *testing.T, env *testEnv, query string, args ...any) int {
	t.Helper()
	var n int
	if err := env.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
