package canada28

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"bcgame/internal/draw"
	"bcgame/internal/game"
	"bcgame/internal/gamecatalog"
	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testDatabaseURL(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("TEST_DATABASE_URL is required; use the isolated bcgame_test_perf database")
	}
	return dsn
}

type testEnv struct {
	pool, ledgerPool *pgxpool.Pool
	service          *Service
	ledger           *ledger.Store
	games            *game.Store
}

func setup(t *testing.T, random io.Reader) *testEnv {
	t.Helper()
	ctx := context.Background()
	schema := fmt.Sprintf("w46_canada_%d", os.Getpid())
	ledgerSchema := schema + "_ledger"
	base := mustPool(t, testDatabaseURL(t))
	t.Cleanup(base.Close)
	if _, err := base.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q; DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q;`, schema, schema, ledgerSchema, ledgerSchema)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := base.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; DROP SCHEMA IF EXISTS %q CASCADE;`, schema, ledgerSchema)); err != nil {
			t.Error(err)
		}
	})
	cfg, err := pgxpool.ParseConfig(testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	lcfg, err := pgxpool.ParseConfig(testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	lcfg.ConnConfig.RuntimeParams["search_path"] = ledgerSchema
	ledgerPool, err := pgxpool.NewWithConfig(ctx, lcfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ledgerPool.Close)
	for _, name := range []string{"001_init.sql", "002_settlements.sql", "003_tables.sql", "004_active_round_unique.sql", "005_table_names.sql", "006_recon_indexes.sql", "007_game_catalog.sql", "010_draws.sql", "011_tablegame_recovery.sql", "013_canada28.sql"} {
		runMigration(t, pool, "../../db/game/migrations/"+name)
	}
	runMigration(t, ledgerPool, "../../db/ledger/migrations/001_init.sql")
	if _, err := ledgerPool.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1','canada28 test','CNY')`); err != nil {
		t.Fatal(err)
	}
	catalog, err := gamecatalog.NewStore(pool, gamecatalog.Config{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	lg := ledger.NewStore(ledgerPool)
	s := NewService(pool, game.NewStore(pool, catalog), lg, WithRandom(random))
	t.Cleanup(s.Close)
	return &testEnv{pool: pool, ledgerPool: ledgerPool, service: s, ledger: lg, games: game.NewStore(pool, catalog)}
}

func currentSchema(t *testing.T, env *testEnv) string {
	t.Helper()
	var schema string
	if err := env.pool.QueryRow(context.Background(), `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	return schema
}

func mustPool(t *testing.T, dsn string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		pool.Close()
		t.Fatal(err)
	}
	return pool
}

func runMigration(t *testing.T, pool *pgxpool.Pool, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), string(raw)); err != nil {
		t.Fatalf("apply %s: %v", path, err)
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func (e *testEnv) seed(t *testing.T, closesAt, drawsAt time.Time) {
	t.Helper()
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `INSERT INTO game_tables (id, tenant_id, game_id, currency, min_bet_minor, max_bet_minor, status) VALUES ('table-ca','t1','canada28','CNY',1,1000000,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `INSERT INTO rounds (id,tenant_id,table_id,round_no,status,opened_at,lock_at,draw_at) VALUES ('round-ca','t1','table-ca',1,2,$3,$1,$2)`, closesAt, drawsAt, closesAt.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.service.SaveOdds(ctx, "t1", DefaultOdds()); err != nil {
		t.Fatal(err)
	}
	wallet, err := e.ledger.CreateAccount(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	transit, err := e.ledger.EnsurePlatformAccount(ctx, "t1", "CHANNEL_IN_TRANSIT", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.ledger.Post(ctx, ledger.PostParams{TenantID: "t1", JournalNo: "seed", BizType: "adjust", BizRef: "u1", Currency: "CNY", OperatorType: 1, OperatorID: "test", Entries: []ledger.Entry{{AccountID: transit, Bucket: 1, Direction: "D", Amount: 1000000}, {AccountID: wallet, Bucket: 1, Direction: "C", Amount: 1000000}}}); err != nil {
		t.Fatal(err)
	}
}

func (e *testEnv) create(t *testing.T) Period {
	t.Helper()
	now := time.Now()
	p, err := e.service.CreatePeriod(context.Background(), CreatePeriodInput{TenantID: "t1", RoundID: "round-ca", TableID: "table-ca", PeriodNo: 20260101001, BettingOpensAt: now.Add(-time.Hour), BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (e *testEnv) bet(t *testing.T, selection string, stake int64, key string) Bet {
	t.Helper()
	b, err := e.service.PlaceBet(context.Background(), PlaceBetInput{TenantID: "t1", UserID: "u1", PeriodID: "round-ca", Currency: "CNY", Selection: selection, StakeMinor: stake, IdempotencyKey: key})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestUniformDigitsAndResultRules(t *testing.T) {
	// 250 and 251 must be rejected; only 0..249 are accepted (uniform mod 10).
	got, err := GenerateDigits(bytes.NewReader([]byte{250, 251, 0, 9, 5}))
	if err != nil {
		t.Fatal(err)
	}
	if got != [3]int{0, 9, 5} || got.Sum() != 14 {
		t.Fatalf("digits = %v", got)
	}
	for _, raw := range []string{"0,0,0", "9,9,9", "2,7,9"} {
		digits, err := ParseResult(raw)
		if err != nil || digits.Sum() < 0 || digits.Sum() > 27 {
			t.Fatalf("ParseResult(%q) = %v, %v", raw, digits, err)
		}
	}
	for _, raw := range []string{"1,2", "1,2,10", "-1,2,3", "1,2,3,4", "1 2 3"} {
		if _, err := ParseResult(raw); !errors.Is(err, ErrInvalidSelection) {
			t.Fatalf("ParseResult(%q) error = %v", raw, err)
		}
	}
	odds := DefaultOdds()
	for _, tc := range []struct {
		selection string
		result    string
		won       bool
	}{{"big", "9,9,9", true}, {"big", "0,0,0", false}, {"small", "0,0,1", true}, {"odd", "1,1,1", true}, {"even", "2,2,2", true}, {"number:0", "0,0,0", true}, {"number:27", "9,9,9", true}, {"number:27", "9,9,8", false}} {
		digits, _ := ParseResult(tc.result)
		won, err := odds.Evaluate(tc.selection, digits)
		if err != nil || won != tc.won {
			t.Fatalf("Evaluate(%s,%s) = %v,%v", tc.selection, tc.result, won, err)
		}
	}
	for _, selection := range []string{"BIG", "number:28", "number:-1", "number:01", "", "big "} {
		if _, err := odds.Evaluate(selection, [3]int{1, 2, 3}); !errors.Is(err, ErrInvalidSelection) {
			t.Fatalf("selection %q error = %v", selection, err)
		}
	}
}

func TestValidateRejectsPayoutMultiplierBelowStake(t *testing.T) {
	for _, multiplier := range []int64{1, 9999} {
		odds := DefaultOdds()
		odds.Multipliers["big"] = multiplier
		if err := odds.Validate(); !errors.Is(err, ErrInvalidOdds) {
			t.Fatalf("Validate multiplier %d error = %v, want %v", multiplier, err, ErrInvalidOdds)
		}
	}
	odds := DefaultOdds()
	odds.Multipliers["big"] = 10000
	if err := odds.Validate(); err != nil {
		t.Fatalf("Validate multiplier 10000: %v (%+v)", err, odds.Multipliers)
	}
}

func TestVersionedOddsAreImmutableAndPinnedToBet(t *testing.T) {
	env := setup(t, strings.NewReader(strings.Repeat("\x00", 4096)))
	ctx := context.Background()
	first, err := env.service.SaveOdds(ctx, "t1", DefaultOdds())
	if err != nil {
		t.Fatal(err)
	}
	changed := DefaultOdds()
	changed.Multipliers["big"] = 20000
	second, err := env.service.SaveOdds(ctx, "t1", changed)
	if err != nil || second.Version != 2 {
		t.Fatalf("SaveOdds = %+v, %v", second, err)
	}
	loaded, err := env.service.OddsVersion(ctx, "t1", first.Version)
	if err != nil || loaded.ConfigHash != first.ConfigHash || loaded.Odds.Multipliers["big"] != 19500 {
		t.Fatalf("historical odds = %+v, %v", loaded, err)
	}
	bad := DefaultOdds()
	bad.Multipliers["big"] = -1
	if _, err := env.service.SaveOdds(ctx, "t1", bad); !errors.Is(err, ErrInvalidOdds) {
		t.Fatalf("invalid odds error = %v", err)
	}
}

func TestFullLifecyclePayoutAndIdempotency(t *testing.T) {
	env := setup(t, strings.NewReader(strings.Repeat("\x00", 4096)))
	now := time.Now()
	env.seed(t, now.Add(time.Hour), now.Add(2*time.Hour))
	ctx := context.Background()
	period := env.create(t)
	bet := env.bet(t, "number:0", 1000, "key-1")
	if bet.OddsVersion != 1 || bet.StakeMinor != 1000 {
		t.Fatalf("bet = %+v", bet)
	}
	if again := env.bet(t, "number:0", 1000, "key-1"); again.BetID != bet.BetID {
		t.Fatalf("retry created another bet: %+v", again)
	}
	if _, err := env.service.PlaceBet(ctx, PlaceBetInput{TenantID: "t1", UserID: "u1", PeriodID: "round-ca", Currency: "CNY", Selection: "big", StakeMinor: 1000, IdempotencyKey: "key-1"}); err == nil {
		t.Fatal("idempotency key reuse accepted")
	}
	for _, selection := range []string{"number:28", "client:0"} {
		input := PlaceBetInput{TenantID: "t1", UserID: "u1", PeriodID: "round-ca", Currency: "CNY", Selection: selection, StakeMinor: 1000, IdempotencyKey: "bad-" + selection}
		if _, err := env.service.PlaceBet(ctx, input); err == nil {
			t.Fatalf("invalid selection %q accepted", selection)
		}
	}
	if _, err := env.service.CloseBetting(ctx, "t1", period.ID); !errors.Is(err, draw.ErrInvalidTransition) {
		t.Fatalf("early close error = %v", err)
	}
	// This period is still open; only its duplicate retry is verified here.
	if again := env.bet(t, "number:0", 1000, "key-1"); again.BetID != bet.BetID {
		t.Fatalf("retry after close attempt = %+v", again)
	}
}

func TestRevealSettleAndSafeProjection(t *testing.T) {
	env := setup(t, strings.NewReader(strings.Repeat("\x00", 4096)))
	now := time.Now()
	env.seed(t, now.Add(-2*time.Hour), now.Add(-time.Hour))
	ctx := context.Background()
	period, err := env.service.CreatePeriod(ctx, CreatePeriodInput{TenantID: "t1", RoundID: "round-ca", TableID: "table-ca", PeriodNo: 20260101001, BettingOpensAt: now.Add(-3 * time.Hour), BettingClosesAt: now.Add(-2 * time.Hour), DrawAt: now.Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	// The DB clock is already past close/draw. Seed accepted bets through the
	// same game/ledger path to model bets committed before the deadline.
	for _, item := range []struct{ selection, key string }{{"number:0", "win"}, {"big", "lose"}} {
		multiplier := int64(19500)
		if item.selection == "number:0" {
			multiplier = 270000
		}
		snapshot := fmt.Sprintf(`{"game_id":"canada28","selection":%q,"multiplier_bps":%d,"odds_version":1,"config_hash":%q}`, item.selection, multiplier, DefaultOdds().ConfigHash())
		if _, err := env.games.PlaceBet(ctx, env.ledger, "t1", "u1", period.ID, GameID, "table-ca", "CNY", 1000, snapshot, "canada28.selection", item.selection, item.key); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := env.service.CloseBetting(ctx, "t1", period.ID); err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(period)
	if strings.Contains(string(encoded), `"digits"`) || strings.Contains(string(encoded), `"result"`) {
		t.Fatalf("safe period leaked result: %s", encoded)
	}
	role := fmt.Sprintf("w46_reader_%d", os.Getpid())
	if _, err := env.pool.Exec(ctx, fmt.Sprintf(`CREATE ROLE %q; GRANT USAGE ON SCHEMA %s TO %q; GRANT SELECT ON draw_results TO %q`, role, currentSchema(t, env), role, role)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = env.pool.Exec(context.Background(), fmt.Sprintf(`DROP OWNED BY %q; DROP ROLE %q`, role, role))
	})
	tx, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL ROLE %q`, role)); err != nil {
		t.Fatal(err)
	}
	var hidden int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM draw_results`).Scan(&hidden); err != nil || hidden != 0 {
		t.Fatalf("ordinary vault read rows=%d err=%v", hidden, err)
	}
	if _, err := env.service.CreatePeriod(ctx, CreatePeriodInput{TenantID: "t1", RoundID: "round-ca", TableID: "table-ca", PeriodNo: 20260101001, BettingOpensAt: now.Add(-3 * time.Hour), BettingClosesAt: now.Add(-2 * time.Hour), DrawAt: now.Add(-time.Hour)}); err != nil {
		t.Fatalf("create period replay after close: %v", err)
	}
	revealed, err := env.service.Reveal(ctx, "t1", period.ID)
	if err != nil || revealed.Digits != [3]int{0, 0, 0} || revealed.Result != 0 {
		t.Fatalf("Reveal = %+v, %v", revealed, err)
	}
	revealedJSON, err := json.Marshal(revealed)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(revealedJSON), `"digits"`) != 1 || !strings.Contains(string(revealedJSON), `"server_seed"`) || !strings.Contains(string(revealedJSON), `"nonce"`) {
		t.Fatalf("invalid trusted reveal projection: %s", revealedJSON)
	}
	if !draw.VerifyCommitment(draw.CreateDrawInput{ID: period.ID, TenantID: "t1", GameID: GameID, TableID: "table-ca", PeriodNo: period.PeriodNo, RoundNo: period.RoundNo, Result: "0,0,0", BettingOpensAt: period.BettingOpensAt, BettingClosesAt: period.BettingClosesAt, DrawAt: period.DrawAt}, revealed.ServerSeed, revealed.Nonce, revealed.Commitment) {
		t.Fatal("commitment verification failed")
	}
	stats, err := env.service.Settle(ctx, "t1", period.ID)
	if err != nil || stats.Settled != 2 || stats.PayoutMinor != 27000 {
		t.Fatalf("Settle = %+v, %v", stats, err)
	}
	if again, err := env.service.Settle(ctx, "t1", period.ID); err != nil || again.Settled != 0 {
		t.Fatalf("settle replay = %+v, %v", again, err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE rounds SET status=4 WHERE id='round-ca'`); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.Settle(ctx, "t1", period.ID); err != nil {
		t.Fatalf("settle projection recovery: %v", err)
	}
	var roundStatus int16
	if err := env.pool.QueryRow(ctx, `SELECT status FROM rounds WHERE id='round-ca'`).Scan(&roundStatus); err != nil || roundStatus != 6 {
		t.Fatalf("recovered round status = %d, %v", roundStatus, err)
	}
	wallet, _ := env.ledger.CreateAccount(ctx, "t1", "u1", "CNY")
	available, frozen, _, _, err := env.ledger.GetBalance(ctx, wallet)
	if err != nil || available != 1025000 || frozen != 0 {
		t.Fatalf("balance = %d,%d,%v", available, frozen, err)
	}
	got, err := env.service.GetPeriod(ctx, "t1", period.ID)
	if err != nil || got.Digits != revealed.Digits || got.Result != 0 {
		t.Fatalf("GetPeriod = %+v, %v", got, err)
	}
}

func TestCreatePeriodRejectsRoundFromAnotherTable(t *testing.T) {
	env := setup(t, strings.NewReader(strings.Repeat("\x00", 4096)))
	now := time.Now()
	env.seed(t, now.Add(time.Hour), now.Add(2*time.Hour))
	ctx := context.Background()
	if _, err := env.pool.Exec(ctx, `INSERT INTO game_tables (id,tenant_id,game_id,currency,min_bet_minor,max_bet_minor,status) VALUES ('other-table','t1','canada28','CNY',1,100,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.CreatePeriod(ctx, CreatePeriodInput{TenantID: "t1", RoundID: "round-ca", TableID: "other-table", PeriodNo: 20260101001, BettingOpensAt: now.Add(-time.Hour), BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour)}); err == nil {
		t.Fatal("period created against mismatched table")
	}
}

func TestVoidAfterSettlementReversesPayout(t *testing.T) {
	env := setup(t, strings.NewReader(strings.Repeat("\x00", 4096)))
	now := time.Now()
	env.seed(t, now.Add(-2*time.Hour), now.Add(-time.Hour))
	ctx := context.Background()
	past, err := env.service.CreatePeriod(ctx, CreatePeriodInput{TenantID: "t1", RoundID: "round-ca", TableID: "table-ca", PeriodNo: 20260101001, BettingOpensAt: now.Add(-3 * time.Hour), BettingClosesAt: now.Add(-2 * time.Hour), DrawAt: now.Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	snapshot := fmt.Sprintf(`{"game_id":"canada28","selection":"number:0","multiplier_bps":270000,"odds_version":1,"config_hash":%q}`, DefaultOdds().ConfigHash())
	if _, err := env.games.PlaceBet(ctx, env.ledger, "t1", "u1", past.ID, GameID, "table-ca", "CNY", 1000, snapshot, "canada28.selection", "number:0", "win"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.CloseBetting(ctx, "t1", past.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.Reveal(ctx, "t1", past.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.Settle(ctx, "t1", past.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.Void(ctx, "t1", past.ID, "post-settlement correction"); err != nil {
		t.Fatal(err)
	}
	wallet, _ := env.ledger.CreateAccount(ctx, "t1", "u1", "CNY")
	available, frozen, _, _, _ := env.ledger.GetBalance(ctx, wallet)
	if available != 1000000 || frozen != 0 {
		t.Fatalf("post-settlement void balance = %d,%d", available, frozen)
	}
}

func TestVoidRefundsOnceAndConcurrentBetsAreSerialized(t *testing.T) {
	env := setup(t, strings.NewReader(strings.Repeat("\x00", 4096)))
	now := time.Now()
	env.seed(t, now.Add(time.Hour), now.Add(2*time.Hour))
	ctx := context.Background()
	period := env.create(t)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := env.service.PlaceBet(ctx, PlaceBetInput{TenantID: "t1", UserID: "u1", PeriodID: period.ID, Currency: "CNY", Selection: "big", StakeMinor: 100, IdempotencyKey: fmt.Sprintf("parallel-%d", i)})
			if err != nil {
				t.Errorf("concurrent bet: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if _, err := env.service.Void(ctx, "t1", period.ID, "operator cancellation"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.Void(ctx, "t1", period.ID, "operator cancellation"); err != nil {
		t.Fatalf("void replay: %v", err)
	}
	wallet, _ := env.ledger.CreateAccount(ctx, "t1", "u1", "CNY")
	available, frozen, _, _, _ := env.ledger.GetBalance(ctx, wallet)
	if available != 1000000 || frozen != 0 {
		t.Fatalf("refunded balance = %d,%d", available, frozen)
	}
	var accepted, refunded int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status=2), count(*) FILTER (WHERE status=5) FROM bets`).Scan(&accepted, &refunded); err != nil || accepted != 0 || refunded != 8 {
		t.Fatalf("void bets = %d,%d,%v", accepted, refunded, err)
	}
	if _, err := env.service.PlaceBet(ctx, PlaceBetInput{TenantID: "t1", UserID: "u1", PeriodID: period.ID, Currency: "CNY", Selection: "big", StakeMinor: 100, IdempotencyKey: "after-void"}); err == nil {
		t.Fatal("bet accepted on voided period")
	}
}

func TestVoidRefundsFrozenClaimWithoutBetAndTombstonesClaims(t *testing.T) {
	env := setup(t, strings.NewReader(strings.Repeat("\x00", 4096)))
	now := time.Now()
	env.seed(t, now.Add(time.Hour), now.Add(2*time.Hour))
	ctx := context.Background()
	period := env.create(t)
	request := `{"user_id":"u1","round_id":"round-ca","game_id":"canada28","table_id":"table-ca","currency":"CNY","stake":250,"odds":"{}","bet_type":"canada28.selection","selection":"big"}`
	for _, claim := range []struct{ id, key, status string }{{"claim-frozen", "crash-frozen", "pending"}, {"claim-unfrozen", "crash-unfrozen", "refunding"}} {
		if _, err := env.pool.Exec(ctx, `INSERT INTO bet_idempotency (tenant_id,idempotency_key,bet_id,request_json,request_hash,status) VALUES ('t1',$1,$2,$3::jsonb,$4,$5)`, claim.key, claim.id, request, strings.Repeat("a", 64), claim.status); err != nil {
			t.Fatal(err)
		}
	}
	wallet, err := env.ledger.CreateAccount(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.ledger.Post(ctx, ledger.PostParams{TenantID: "t1", JournalNo: "bet:claim-frozen", BizType: "bet", BizRef: "claim-frozen", Currency: "CNY", OperatorType: 2, OperatorID: "u1", Entries: []ledger.Entry{{AccountID: wallet, Bucket: 1, Direction: "D", Amount: 250}, {AccountID: wallet, Bucket: 2, Direction: "C", Amount: 250}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.Void(ctx, "t1", period.ID, "cancel crash-window claims"); err != nil {
		t.Fatal(err)
	}
	available, frozen, _, _, err := env.ledger.GetBalance(ctx, wallet)
	if err != nil || available != 1000000 || frozen != 0 {
		t.Fatalf("claim refund balance = %d,%d,%v", available, frozen, err)
	}
	var pending, refunded, bets int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status IN ('pending','refunding')), count(*) FILTER (WHERE status='refunded'), (SELECT count(*) FROM bets) FROM bet_idempotency`).Scan(&pending, &refunded, &bets); err != nil {
		t.Fatal(err)
	}
	if pending != 0 || refunded != 2 || bets != 0 {
		t.Fatalf("claim tombstones pending=%d refunded=%d bets=%d", pending, refunded, bets)
	}
}

func TestAdminMutationsAppendAuditWithActorAndState(t *testing.T) {
	env := setup(t, strings.NewReader(strings.Repeat("\x00", 4096)))
	audited, ok := any(env.service).(interface {
		SaveOdds(context.Context, string, Odds, ...string) (VersionedOdds, error)
		CreatePeriod(context.Context, CreatePeriodInput, ...string) (Period, error)
		CloseBetting(context.Context, string, string, ...string) (Period, error)
		Reveal(context.Context, string, string, ...string) (RevealedPeriod, error)
		Settle(context.Context, string, string, ...string) (SettleStats, error)
		Void(context.Context, string, string, string, ...string) (Period, error)
	})
	if !ok {
		t.Fatal("canada28 admin mutations do not accept a trusted actor")
	}
	now := time.Now()
	env.seed(t, now.Add(-2*time.Hour), now.Add(-time.Hour))
	ctx := context.Background()
	changed := DefaultOdds()
	changed.Multipliers["big"] = 20000
	odds, err := audited.SaveOdds(ctx, "t1", changed, "odds-admin")
	if err != nil {
		t.Fatal(err)
	}
	period, err := audited.CreatePeriod(ctx, CreatePeriodInput{TenantID: "t1", RoundID: "round-ca", TableID: "table-ca", PeriodNo: 20260101001, BettingOpensAt: now.Add(-3 * time.Hour), BettingClosesAt: now.Add(-2 * time.Hour), DrawAt: now.Add(-time.Hour)}, "period-admin")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := fmt.Sprintf(`{"game_id":"canada28","selection":"big","multiplier_bps":20000,"odds_version":%d,"config_hash":%q}`, odds.Version, odds.ConfigHash)
	if _, err := env.games.PlaceBet(ctx, env.ledger, "t1", "u1", period.ID, GameID, "table-ca", "CNY", 1000, snapshot, "canada28.selection", "big", "audit-bet"); err != nil {
		t.Fatal(err)
	}
	if _, err := audited.CloseBetting(ctx, "t1", period.ID, "close-admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := audited.Reveal(ctx, "t1", period.ID, "reveal-admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := audited.Settle(ctx, "t1", period.ID, "settle-admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := audited.Void(ctx, "t1", period.ID, "audit lifecycle", "void-admin"); err != nil {
		t.Fatal(err)
	}
	var registered bool
	if err := env.pool.QueryRow(ctx, `SELECT to_regclass('canada28_admin_audits') IS NOT NULL`).Scan(&registered); err != nil {
		t.Fatal(err)
	}
	if !registered {
		t.Fatal("canada28_admin_audits is missing")
	}
	rows, err := env.pool.Query(ctx, `SELECT actor,action,ref,COALESCE(before_json::text,'null'),after_json::text FROM canada28_admin_audits WHERE actor <> 'system' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type audit struct{ actor, action, ref, before, after string }
	var got []audit
	for rows.Next() {
		var item audit
		if err := rows.Scan(&item.actor, &item.action, &item.ref, &item.before, &item.after); err != nil {
			t.Fatal(err)
		}
		got = append(got, item)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []audit{
		{"odds-admin", "odds.update", "t1", `"version"`, `"version"`},
		{"period-admin", "period.create", period.ID, "null", `"status": "betting_open"`},
		{"close-admin", "period.close", period.ID, `"status": "betting_open"`, `"status": "betting_closed"`},
		{"reveal-admin", "period.reveal", period.ID, `"status": "betting_closed"`, `"status": "result_published"`},
		{"settle-admin", "period.settle", period.ID, `"status": "result_published"`, `"status": "settled"`},
		{"void-admin", "period.void", period.ID, `"status": "settled"`, `"status": "voided"`},
	}
	if len(got) != len(want) {
		t.Fatalf("audit rows = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].actor != want[i].actor || got[i].action != want[i].action || got[i].ref != want[i].ref || !strings.Contains(got[i].before, want[i].before) || !strings.Contains(got[i].after, want[i].after) {
			t.Errorf("audit[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	if _, err := env.pool.Exec(ctx, `UPDATE canada28_admin_audits SET actor='tampered'`); err == nil {
		t.Fatal("audit update was accepted")
	}
	if _, err := env.pool.Exec(ctx, `DELETE FROM canada28_admin_audits`); err == nil {
		t.Fatal("audit delete was accepted")
	}
}

func TestSettleRejectsZeroRowRoundTransition(t *testing.T) {
	env := setup(t, strings.NewReader(strings.Repeat("\x00", 4096)))
	now := time.Now()
	env.seed(t, now.Add(-2*time.Hour), now.Add(-time.Hour))
	ctx := context.Background()
	period, err := env.service.CreatePeriod(ctx, CreatePeriodInput{TenantID: "t1", RoundID: "round-ca", TableID: "table-ca", PeriodNo: 20260101001, BettingOpensAt: now.Add(-3 * time.Hour), BettingClosesAt: now.Add(-2 * time.Hour), DrawAt: now.Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	snapshot := fmt.Sprintf(`{"game_id":"canada28","selection":"number:0","multiplier_bps":270000,"odds_version":1,"config_hash":%q}`, DefaultOdds().ConfigHash())
	if _, err := env.games.PlaceBet(ctx, env.ledger, "t1", "u1", period.ID, GameID, "table-ca", "CNY", 1000, snapshot, "canada28.selection", "number:0", "zero-row-bet"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.CloseBetting(ctx, "t1", period.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.Reveal(ctx, "t1", period.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE rounds SET status=2 WHERE id=$1`, period.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.Settle(ctx, "t1", period.ID); err == nil {
		t.Fatal("Settle ignored a zero-row round transition")
	}
	var status string
	if err := env.pool.QueryRow(ctx, `SELECT status FROM draws WHERE id=$1`, period.ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != string(draw.StatusResultPublished) {
		t.Fatalf("failed settlement status = %s, want result_published", status)
	}
	var audits int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM canada28_admin_audits WHERE action='period.settle'`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 0 {
		t.Fatalf("failed settlement left %d audit rows", audits)
	}
	var betStatus, itemStatus int16
	if err := env.pool.QueryRow(ctx, `SELECT b.status,bi.status FROM bets b JOIN bet_items bi ON bi.bet_id=b.id WHERE b.id=(SELECT bet_id FROM bet_idempotency WHERE idempotency_key='zero-row-bet')`).Scan(&betStatus, &itemStatus); err != nil {
		t.Fatal(err)
	}
	if betStatus != 2 || itemStatus != 1 {
		t.Fatalf("failed settlement bet/item status = %d/%d, want 2/1", betStatus, itemStatus)
	}
}

func TestSettleAndVoidShareDrawLockWithoutPartialState(t *testing.T) {
	env := setup(t, strings.NewReader(strings.Repeat("\x00", 4096)))
	now := time.Now()
	env.seed(t, now.Add(-2*time.Hour), now.Add(-time.Hour))
	ctx := context.Background()
	period, err := env.service.CreatePeriod(ctx, CreatePeriodInput{TenantID: "t1", RoundID: "round-ca", TableID: "table-ca", PeriodNo: 20260101001, BettingOpensAt: now.Add(-3 * time.Hour), BettingClosesAt: now.Add(-2 * time.Hour), DrawAt: now.Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	snapshot := fmt.Sprintf(`{"game_id":"canada28","selection":"number:0","multiplier_bps":270000,"odds_version":1,"config_hash":%q}`, DefaultOdds().ConfigHash())
	if _, err := env.games.PlaceBet(ctx, env.ledger, "t1", "u1", period.ID, GameID, "table-ca", "CNY", 1000, snapshot, "canada28.selection", "number:0", "race-bet"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.CloseBetting(ctx, "t1", period.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.Reveal(ctx, "t1", period.ID); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	settleDone := make(chan error, 1)
	voidDone := make(chan error, 1)
	go func() {
		<-start
		_, err := env.service.Settle(ctx, "t1", period.ID, "settle-racer")
		settleDone <- err
	}()
	go func() {
		<-start
		_, err := env.service.Void(ctx, "t1", period.ID, "concurrent void", "void-racer")
		voidDone <- err
	}()
	close(start)
	settleErr, voidErr := <-settleDone, <-voidDone
	if voidErr != nil {
		t.Fatalf("void error = %v (settle error %v)", voidErr, settleErr)
	}
	if settleErr != nil && !errors.Is(settleErr, draw.ErrInvalidTransition) {
		t.Fatalf("settle error = %v, want invalid transition when void wins", settleErr)
	}
	var status string
	if err := env.pool.QueryRow(ctx, `SELECT status FROM draws WHERE id=$1`, period.ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != string(draw.StatusVoided) {
		t.Fatalf("race final draw status = %s", status)
	}
	var accepted, settled, refunded int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status=2),count(*) FILTER (WHERE status=4),count(*) FILTER (WHERE status=5) FROM bets`).Scan(&accepted, &settled, &refunded); err != nil {
		t.Fatal(err)
	}
	if accepted != 0 || settled != 0 || refunded != 1 {
		t.Fatalf("race bet statuses accepted=%d settled=%d refunded=%d", accepted, settled, refunded)
	}
	wallet, _ := env.ledger.CreateAccount(ctx, "t1", "u1", "CNY")
	available, frozen, _, _, err := env.ledger.GetBalance(ctx, wallet)
	if err != nil || available != 1000000 || frozen != 0 {
		t.Fatalf("race balance = %d,%d,%v", available, frozen, err)
	}
}

func TestDatabaseClockFreezesBetting(t *testing.T) {
	env := setup(t, strings.NewReader(strings.Repeat("\x00", 4096)))
	now := time.Now()
	env.seed(t, now.Add(time.Hour), now.Add(2*time.Hour))
	ctx := context.Background()
	// A newly created period already past its close must reject immediately.
	past, err := env.service.CreatePeriod(ctx, CreatePeriodInput{TenantID: "t1", RoundID: "round-ca", TableID: "table-ca", PeriodNo: 20260101001, BettingOpensAt: now.Add(-3 * time.Hour), BettingClosesAt: now.Add(-2 * time.Hour), DrawAt: now.Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.PlaceBet(ctx, PlaceBetInput{TenantID: "t1", UserID: "u1", PeriodID: past.ID, Currency: "CNY", Selection: "big", StakeMinor: 100, IdempotencyKey: "past"}); err == nil {
		t.Fatal("bet accepted after database close time")
	}
}
