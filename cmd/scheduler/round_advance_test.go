package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"bcgame/internal/canada28"
	"bcgame/internal/draw"
	"bcgame/internal/game"
	"bcgame/internal/gamecatalog"
	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5/pgxpool"
)

const roundAdvanceTestDatabaseURL = "postgres://postgres@127.0.0.1:54329/bcgame_test_game?sslmode=disable"

type roundAdvanceEnv struct {
	gamePool, ledgerPool *pgxpool.Pool
	games                *game.Store
	ledgerStore          *ledger.Store
	service              *canada28.Service
	jobs                 []Job
	logs                 *bytes.Buffer
	closePools           func()
	roundAdvanceInterval time.Duration
	oddsCache            map[string]canada28.VersionedOdds
}

func newRoundAdvanceEnv(t *testing.T, tenants []string, interval time.Duration) *roundAdvanceEnv {
	t.Helper()
	ctx := context.Background()
	schema := fmt.Sprintf("sched_round_adv_%d", os.Getpid())
	ledgerSchema := schema + "_ledger"
	promoSchema := schema + "_promo"

	admin, err := newSchedulerPool(roundAdvanceTestDatabaseURL, "public")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	for _, name := range []string{schema, ledgerSchema, promoSchema} {
		if _, err := admin.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q`, name, name)); err != nil {
			t.Fatalf("reset %s: %v", name, err)
		}
	}
	t.Cleanup(func() {
		cleanup := context.Background()
		for _, name := range []string{schema, ledgerSchema, promoSchema} {
			if _, err := admin.Exec(cleanup, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE`, name)); err != nil {
				t.Errorf("cleanup %s: %v", name, err)
			}
		}
	})

	schemas := Schemas{
		Deposit: schema + "_deposit", Withdraw: schema + "_withdraw", Game: schema,
		Notify: schema + "_notify", Recon: schema + "_recon", Ledger: ledgerSchema, Auth: schema + "_auth", Promo: schema + "_promo",
	}
	gamePool, err := newSchedulerPool(roundAdvanceTestDatabaseURL, schemas.Game)
	if err != nil {
		t.Fatal(err)
	}
	ledgerPool, err := newSchedulerPool(roundAdvanceTestDatabaseURL, schemas.Ledger)
	if err != nil {
		gamePool.Close()
		t.Fatal(err)
	}
	for _, file := range []string{
		"001_init.sql", "002_settlements.sql", "003_tables.sql", "004_active_round_unique.sql",
		"005_table_names.sql", "006_recon_indexes.sql", "007_game_catalog.sql", "008_table_rounds.sql",
		"009_slots.sql", "010_draws.sql", "011_tablegame_recovery.sql", "012_normalize_sicbo_game_id.sql",
		"013_canada28.sql", "014_aviator_racing.sql", "015_draws_table_queries.sql",
	} {
		raw, err := os.ReadFile("../../db/game/migrations/" + file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := gamePool.Exec(ctx, string(raw)); err != nil {
			t.Fatalf("apply game migration %s: %v", file, err)
		}
	}
	for _, file := range []string{"001_init.sql", "002_platform_subjects.sql"} {
		raw, err := os.ReadFile("../../db/ledger/migrations/" + file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ledgerPool.Exec(ctx, string(raw)); err != nil {
			t.Fatalf("apply ledger migration %s: %v", file, err)
		}
	}
	promoPool, err := newSchedulerPool(roundAdvanceTestDatabaseURL, promoSchema)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"001_init.sql", "002_turnover_events.sql", "003_campaign_metadata.sql"} {
		raw, err := os.ReadFile("../../db/promo/migrations/" + file)
		if err != nil {
			promoPool.Close()
			t.Fatal(err)
		}
		if _, err := promoPool.Exec(ctx, string(raw)); err != nil {
			promoPool.Close()
			t.Fatalf("apply promo migration %s: %v", file, err)
		}
	}
	promoPool.Close()

	ledgerStore := ledger.NewStore(ledgerPool)
	for _, tenant := range append(append([]string{}, tenants...), "t-unconfigured") {
		if _, err := ledgerPool.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ($1, $2, 'CNY') ON CONFLICT (id) DO NOTHING`, tenant, "scheduler round advance test"); err != nil {
			t.Fatal(err)
		}
	}

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	jobs, closePools, err := newJobs(ctx, Config{
		Version: 1, DatabaseURL: roundAdvanceTestDatabaseURL, Schemas: schemas, Tenants: tenants,
		Intervals: Intervals{
			DepositRetry: time.Minute, SettlementSweep: time.Minute,
			BetRecovery: 5 * time.Second, SlotRecovery: 30 * time.Second, RoundAdvance: interval,
			NotifyDispatch: time.Minute, NotifyFanout: time.Minute, Integrity: time.Hour,
			DepositSweep: time.Minute, PayoutPoll: time.Minute, KYCExpiry: time.Hour, KYCGC: time.Hour,
		},
	}, logger)
	if err != nil {
		closePools()
		t.Fatal(err)
	}
	catalog, err := gamecatalog.NewStore(gamePool, gamecatalog.Config{Schema: schemas.Game})
	if err != nil {
		t.Fatal(err)
	}
	gameStore := game.NewStore(gamePool, catalog)
	service := canada28.NewService(gamePool, gameStore, ledgerStore)
	return &roundAdvanceEnv{
		gamePool: gamePool, ledgerPool: ledgerPool, games: gameStore, ledgerStore: ledgerStore, service: service,
		jobs: jobs, logs: &logs, closePools: closePools,
		roundAdvanceInterval: interval,
		oddsCache:            make(map[string]canada28.VersionedOdds),
	}
}

func (e *roundAdvanceEnv) job(t *testing.T) Job {
	t.Helper()
	for _, job := range e.jobs {
		if job.Name() == "roundAdvance" {
			scheduled, ok := job.(intervalJob)
			if !ok {
				t.Fatalf("roundAdvance job does not report an interval")
			}
			if scheduled.Interval() != e.roundAdvanceInterval {
				t.Fatalf("roundAdvance interval = %v, want %v", scheduled.Interval(), e.roundAdvanceInterval)
			}
			return job
		}
	}
	t.Fatalf("roundAdvance job is not registered in %v", jobNames(e.jobs))
	return nil
}

func jobNames(jobs []Job) []string {
	names := make([]string, 0, len(jobs))
	for _, job := range jobs {
		names = append(names, job.Name())
	}
	return names
}

// seedPeriod mirrors operator setup: a table with a schedule whose betting
// window is already closed, created through the kernel so commitments and
// audits stay identical to production.
func (e *roundAdvanceEnv) seedPeriod(t *testing.T, tenant, tableID, periodID string, periodNo int64, closesAt, drawAt time.Time) canada28.Period {
	t.Helper()
	ctx := context.Background()
	opensAt := closesAt.Add(-time.Hour)
	if _, err := e.gamePool.Exec(ctx, `
		INSERT INTO game_tables (id, tenant_id, game_id, currency, min_bet_minor, max_bet_minor, status)
		VALUES ($1, $2, 'canada28', 'CNY', 1, 1000000, 1)`, tableID, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := e.gamePool.Exec(ctx, `
		INSERT INTO rounds (id, tenant_id, table_id, round_no, status, opened_at, lock_at, draw_at)
		VALUES ($1, $2, $3, $4, 1, $5, $6, $7)`, periodID, tenant, tableID, periodNo, opensAt, closesAt, drawAt); err != nil {
		t.Fatal(err)
	}
	if _, err := e.odds(t, tenant); err != nil {
		t.Fatal(err)
	}
	period, err := e.service.CreatePeriod(ctx, canada28.CreatePeriodInput{
		TenantID: tenant, RoundID: periodID, TableID: tableID, PeriodNo: periodNo,
		BettingOpensAt: opensAt, BettingClosesAt: closesAt, DrawAt: drawAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	return period
}

func (e *roundAdvanceEnv) odds(t *testing.T, tenant string) (canada28.VersionedOdds, error) {
	t.Helper()
	if cached, ok := e.oddsCache[tenant]; ok {
		return cached, nil
	}
	versioned, err := e.service.SaveOdds(context.Background(), tenant, canada28.DefaultOdds())
	if err != nil {
		return canada28.VersionedOdds{}, err
	}
	e.oddsCache[tenant] = versioned
	return versioned, nil
}

// placeBet pins the bet to the active odds version the way the gateway does,
// because the kernel only accepts new bets while the betting window is open.
func (e *roundAdvanceEnv) placeBet(t *testing.T, tenant, userID string, period canada28.Period, selection string, stake int64, key string) string {
	t.Helper()
	versioned, err := e.odds(t, tenant)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := fmt.Sprintf(`{"game_id":"canada28","selection":%q,"multiplier_bps":%d,"odds_version":%d,"config_hash":%q}`,
		selection, versioned.Odds.Multipliers[selection], versioned.Version, versioned.ConfigHash)
	betID, err := e.games.PlaceBet(context.Background(), e.ledgerStore, tenant, userID, period.ID, canada28.GameID,
		period.TableID, "CNY", stake, snapshot, "canada28.selection", selection, key)
	if err != nil {
		t.Fatal(err)
	}
	return betID
}

func (e *roundAdvanceEnv) fund(t *testing.T, tenant, userID string, amount int64) {
	t.Helper()
	ctx := context.Background()
	wallet, err := e.ledgerStore.CreateAccount(ctx, tenant, userID, "CNY")
	if err != nil {
		t.Fatal(err)
	}
	transit, err := e.ledgerStore.EnsurePlatformAccount(ctx, tenant, "CHANNEL_IN_TRANSIT", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.ledgerStore.Post(ctx, ledger.PostParams{
		TenantID: tenant, JournalNo: "round-advance:seed:" + tenant + ":" + userID,
		BizType: "adjust", BizRef: userID, Currency: "CNY", OperatorType: 1, OperatorID: "system",
		Entries: []ledger.Entry{
			{AccountID: transit, Bucket: 1, Direction: "D", Amount: amount},
			{AccountID: wallet, Bucket: 1, Direction: "C", Amount: amount},
		},
	}); err != nil {
		t.Fatal(err)
	}
}

func (e *roundAdvanceEnv) drawStatus(t *testing.T, tenant, periodID string) string {
	t.Helper()
	var status string
	if err := e.gamePool.QueryRow(context.Background(),
		`SELECT status FROM draws WHERE tenant_id=$1 AND id=$2`, tenant, periodID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	return status
}

func (e *roundAdvanceEnv) lifecycleAudits(t *testing.T, tenant, periodID string) int {
	t.Helper()
	var count int
	if err := e.gamePool.QueryRow(context.Background(), `
		SELECT count(*) FROM canada28_admin_audits
		WHERE tenant_id=$1 AND ref=$2 AND actor='system'
		  AND action IN ('period.close','period.reveal','period.settle')`, tenant, periodID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func (e *roundAdvanceEnv) betStatus(t *testing.T, betID string) int16 {
	t.Helper()
	var status int16
	if err := e.gamePool.QueryRow(context.Background(), `SELECT status FROM bets WHERE id=$1`, betID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	return status
}

func (e *roundAdvanceEnv) logsContain(t *testing.T, want string) {
	t.Helper()
	if !strings.Contains(e.logs.String(), want) {
		t.Fatalf("logs missing %q: %s", want, e.logs.String())
	}
}

func TestRoundAdvanceJobSettlesDueCanada28Periods(t *testing.T) {
	env := newRoundAdvanceEnv(t, []string{"t1", "t2"}, 7*time.Second)
	defer env.service.Close()
	defer env.closePools()
	ctx := context.Background()
	now := time.Now().UTC()

	// t1 owns a funded bet on a due period, t2 a due period without bets, and
	// the unconfigured tenant keeps an identical due period that must stay put.
	due := env.seedPeriod(t, "t1", "adv-table-t1", "adv-period-t1", 20260101001, now.Add(-2*time.Hour), now.Add(-time.Hour))
	env.fund(t, "t1", "adv-user", 100_000)
	betID := env.placeBet(t, "t1", "adv-user", due, "big", 1_000, "adv-bet-t1")
	env.seedPeriod(t, "t2", "adv-table-t2", "adv-period-t2", 20260101001, now.Add(-2*time.Hour), now.Add(-time.Hour))
	env.seedPeriod(t, "t-unconfigured", "adv-table-t3", "adv-period-t3", 20260101001, now.Add(-2*time.Hour), now.Add(-time.Hour))

	if err := env.job(t).Run(ctx); err != nil {
		t.Fatalf("round advance job: %v", err)
	}
	env.logsContain(t, `"msg":"round advance completed"`)
	env.logsContain(t, `"tenant_id":"t1"`)
	env.logsContain(t, `"scanned":1`)
	env.logsContain(t, `"closed":1`)
	env.logsContain(t, `"revealed":1`)
	env.logsContain(t, `"settled":1`)
	env.logsContain(t, `"tenant_id":"t2"`)

	for _, tenant := range []string{"t1", "t2"} {
		if got := env.drawStatus(t, tenant, "adv-period-"+tenant); got != string(draw.StatusSettled) {
			t.Fatalf("tenant %s period status = %s, want %s", tenant, got, draw.StatusSettled)
		}
	}
	if got := env.drawStatus(t, "t-unconfigured", "adv-period-t3"); got != string(draw.StatusBettingOpen) {
		t.Fatalf("unconfigured tenant period status = %s, want %s", got, draw.StatusBettingOpen)
	}
	if got := env.betStatus(t, betID); got != 4 {
		t.Fatalf("advanced bet status = %d, want 4", got)
	}
	if posted, err := env.ledgerStore.JournalExists(ctx, "settle:"+betID); err != nil || !posted {
		t.Fatalf("settlement journal posted=%v err=%v", posted, err)
	}
	var roundStatus int16
	if err := env.gamePool.QueryRow(ctx, `SELECT status FROM rounds WHERE id='adv-period-t1'`).Scan(&roundStatus); err != nil {
		t.Fatal(err)
	}
	if roundStatus != 6 {
		t.Fatalf("advanced round status = %d, want 6", roundStatus)
	}

	audits := map[string]int{
		"t1:adv-period-t1": env.lifecycleAudits(t, "t1", "adv-period-t1"),
		"t2:adv-period-t2": env.lifecycleAudits(t, "t2", "adv-period-t2"),
	}
	if audits["t1:adv-period-t1"] != 3 || audits["t2:adv-period-t2"] != 3 {
		t.Fatalf("lifecycle audits = %v, want 3 system entries per period", audits)
	}

	env.logs.Reset()
	if err := env.job(t).Run(ctx); err != nil {
		t.Fatalf("round advance replay: %v", err)
	}
	env.logsContain(t, `"scanned":0`)
	if env.lifecycleAudits(t, "t1", "adv-period-t1") != audits["t1:adv-period-t1"] {
		t.Fatal("replay duplicated lifecycle audits")
	}
	if env.lifecycleAudits(t, "t2", "adv-period-t2") != audits["t2:adv-period-t2"] {
		t.Fatal("replay duplicated lifecycle audits")
	}
}

func TestRoundAdvanceJobReportsStatsWhenOnePeriodFails(t *testing.T) {
	env := newRoundAdvanceEnv(t, []string{"t1"}, 7*time.Second)
	defer env.service.Close()
	defer env.closePools()
	ctx := context.Background()
	now := time.Now().UTC()

	broken := env.seedPeriod(t, "t1", "adv-broken-table", "adv-broken", 20260101001, now.Add(-4*time.Hour), now.Add(-3*time.Hour))
	if _, err := env.service.CloseBetting(ctx, "t1", broken.ID); err != nil {
		t.Fatal(err)
	}
	// A round that left the closed state mid-lifecycle makes the reveal step
	// fail while the scheduler must still advance and report the other period.
	if _, err := env.gamePool.Exec(ctx, `UPDATE rounds SET status=2 WHERE id=$1`, broken.ID); err != nil {
		t.Fatal(err)
	}
	env.seedPeriod(t, "t1", "adv-good-table", "adv-good", 20260101002, now.Add(-3*time.Hour), now.Add(-2*time.Hour))

	err := env.job(t).Run(ctx)
	if err == nil || !strings.Contains(err.Error(), broken.ID) || !errors.Is(err, draw.ErrInvalidTransition) {
		t.Fatalf("round advance error = %v", err)
	}
	env.logsContain(t, `"msg":"round advance completed"`)
	env.logsContain(t, `"scanned":2`)
	env.logsContain(t, `"settled":1`)
	env.logsContain(t, `"failed":1`)
	if got := env.drawStatus(t, "t1", "adv-good"); got != string(draw.StatusSettled) {
		t.Fatalf("healthy period status = %s, want %s", got, draw.StatusSettled)
	}
	if got := env.drawStatus(t, "t1", "adv-broken"); got != string(draw.StatusBettingClosed) {
		t.Fatalf("failed period status = %s, want %s", got, draw.StatusBettingClosed)
	}
}
