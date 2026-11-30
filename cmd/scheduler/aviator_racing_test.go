package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"bcgame/internal/aviator"
	"bcgame/internal/draw"
	"bcgame/internal/gamecatalog"
	"bcgame/internal/ledger"
	"bcgame/internal/racing"

	"github.com/jackc/pgx/v5/pgxpool"
)

const gameAdvanceTestDatabaseURL = "postgres://postgres@127.0.0.1:54329/bcgame_test_game?sslmode=disable"

// gameAdvanceEnv mirrors roundAdvanceEnv for the self-built crash and racing
// kernels: pid-isolated schemas, the real migrations, and the job list built by
// newJobs, which is the production construction path under test.
type gameAdvanceEnv struct {
	gamePool, ledgerPool   *pgxpool.Pool
	ledgerStore            *ledger.Store
	catalog                *gamecatalog.Store
	aviator                *aviator.Service
	racing                 *racing.Service
	jobs                   []Job
	logs                   *bytes.Buffer
	closePools             func()
	roundAdvanceInterval   time.Duration
	refundRecoveryInterval time.Duration
}

func newGameAdvanceEnv(t *testing.T, tenants []string, advanceInterval, recoveryInterval time.Duration) *gameAdvanceEnv {
	t.Helper()
	ctx := context.Background()
	schema := fmt.Sprintf("sched_game_adv_%d", os.Getpid())
	ledgerSchema := schema + "_ledger"
	promoSchema := schema + "_promo"

	admin, err := newSchedulerPool(gameAdvanceTestDatabaseURL, "public")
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
	gamePool, err := newSchedulerPool(gameAdvanceTestDatabaseURL, schemas.Game)
	if err != nil {
		t.Fatal(err)
	}
	ledgerPool, err := newSchedulerPool(gameAdvanceTestDatabaseURL, schemas.Ledger)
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
	promoPool, err := newSchedulerPool(gameAdvanceTestDatabaseURL, promoSchema)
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
		if _, err := ledgerPool.Exec(ctx,
			`INSERT INTO tenants (id, name, base_currency) VALUES ($1, $2, 'CNY') ON CONFLICT (id) DO NOTHING`,
			tenant, "scheduler game advance test"); err != nil {
			t.Fatal(err)
		}
	}

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	jobs, closePools, err := newJobs(ctx, Config{
		Version: 1, DatabaseURL: gameAdvanceTestDatabaseURL, Schemas: schemas, Tenants: tenants,
		Intervals: Intervals{
			DepositRetry: time.Minute, SettlementSweep: time.Minute,
			BetRecovery: recoveryInterval, SlotRecovery: 30 * time.Second, RoundAdvance: advanceInterval,
			NotifyDispatch: time.Minute, NotifyFanout: time.Minute, Integrity: time.Hour,
			DepositSweep: time.Minute, PayoutPoll: time.Minute, KYCExpiry: time.Hour, KYCGC: time.Hour,
		},
	}, logger)
	if err != nil {
		closePools()
		t.Fatal(err)
	}
	// Seeding goes through the same constructors newJobs uses, so the switch and
	// settlement behaviour asserted here is the behaviour the jobs run with.
	catalogStore, err := gamecatalog.NewStore(gamePool, gamecatalog.Config{Schema: schemas.Game})
	if err != nil {
		closePools()
		t.Fatal(err)
	}
	aviatorService, err := newAviatorService(gamePool, ledgerStore, catalogStore)
	if err != nil {
		closePools()
		t.Fatal(err)
	}
	racingService, err := newRacingService(gamePool, ledgerStore, catalogStore)
	if err != nil {
		closePools()
		t.Fatal(err)
	}
	return &gameAdvanceEnv{
		gamePool: gamePool, ledgerPool: ledgerPool, ledgerStore: ledgerStore, catalog: catalogStore,
		aviator: aviatorService, racing: racingService, jobs: jobs, logs: &logs, closePools: closePools,
		roundAdvanceInterval: advanceInterval, refundRecoveryInterval: recoveryInterval,
	}
}

func (e *gameAdvanceEnv) job(t *testing.T, name string, want time.Duration) Job {
	t.Helper()
	for _, job := range e.jobs {
		if job.Name() != name {
			continue
		}
		scheduled, ok := job.(intervalJob)
		if !ok {
			t.Fatalf("%s does not report an interval", name)
		}
		if scheduled.Interval() != want {
			t.Fatalf("%s interval = %v, want %v", name, scheduled.Interval(), want)
		}
		return job
	}
	t.Fatalf("%s is not registered in %v", name, jobNames(e.jobs))
	return nil
}

func (e *gameAdvanceEnv) logsContain(t *testing.T, want string) {
	t.Helper()
	if !strings.Contains(e.logs.String(), want) {
		t.Fatalf("logs missing %q: %s", want, e.logs.String())
	}
}

func (e *gameAdvanceEnv) fund(t *testing.T, tenant, userID string, amount int64) {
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
		TenantID: tenant, JournalNo: fmt.Sprintf("game-advance:seed:%s:%s:%d", tenant, userID, amount),
		BizType: "adjust", BizRef: userID, Currency: "CNY", OperatorType: 1, OperatorID: "system",
		Entries: []ledger.Entry{
			{AccountID: transit, Bucket: 1, Direction: "D", Amount: amount},
			{AccountID: wallet, Bucket: 1, Direction: "C", Amount: amount},
		},
	}); err != nil {
		t.Fatal(err)
	}
}

func (e *gameAdvanceEnv) balance(t *testing.T, tenant, userID string) (available, frozen int64) {
	t.Helper()
	ctx := context.Background()
	accountID, err := e.ledgerStore.CreateAccount(ctx, tenant, userID, "CNY")
	if err != nil {
		t.Fatal(err)
	}
	available, frozen, _, _, err = e.ledgerStore.GetBalance(ctx, accountID)
	if err != nil {
		t.Fatal(err)
	}
	return available, frozen
}

func (e *gameAdvanceEnv) drawStatus(t *testing.T, tenant, roundID string) string {
	t.Helper()
	var status string
	if err := e.gamePool.QueryRow(context.Background(),
		`SELECT status FROM draws WHERE tenant_id=$1 AND id=$2`, tenant, roundID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	return status
}

func (e *gameAdvanceEnv) betStatus(t *testing.T, table, betID string) string {
	t.Helper()
	if table != "aviator_bets" && table != "racing_bets" {
		t.Fatalf("unexpected bet table %q", table)
	}
	var status string
	if err := e.gamePool.QueryRow(context.Background(),
		fmt.Sprintf(`SELECT status FROM %s WHERE id=$1`, table), betID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	return status
}

func (e *gameAdvanceEnv) journalCount(t *testing.T, journalNo string) int {
	t.Helper()
	var count int
	if err := e.ledgerPool.QueryRow(context.Background(),
		`SELECT count(*) FROM ledger_idempotency WHERE journal_no=$1`, journalNo).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// seedAviatorRound creates a due-soon aviator round through the kernel. A positive
// stake also places one bet and returns its id; stake 0 seeds an idle round, which
// is what tenants without a catalog row can have.
func (e *gameAdvanceEnv) seedAviatorRound(t *testing.T, tenant, roundID string, periodNo int64, stake int64) string {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	round, err := e.aviator.CreateRound(ctx, aviator.CreateRoundInput{
		ID: roundID, TenantID: tenant, TableID: "adv-aviator-table", PeriodNo: periodNo, RoundNo: 1,
		BettingOpensAt: now, BettingClosesAt: now.Add(250 * time.Millisecond), DrawAt: now.Add(700 * time.Millisecond),
	})
	if err != nil {
		t.Fatalf("aviator CreateRound: %v", err)
	}
	if stake <= 0 {
		return ""
	}
	e.fund(t, tenant, "adv-user", 1_000_000)
	bet, err := e.aviator.PlaceBet(ctx, aviator.BetRequest{
		TenantID: tenant, UserID: "adv-user", RoundID: round.ID, Currency: "CNY",
		StakeMinor: stake, IdempotencyKey: roundID + "-bet",
	})
	if err != nil {
		t.Fatalf("aviator PlaceBet: %v", err)
	}
	return bet.ID
}

// seedRacingRound mirrors the aviator seed for a race and bets the sealed winner so
// the pass must move a non-zero payout.
func (e *gameAdvanceEnv) seedRacingRound(t *testing.T, tenant, roundID string, periodNo int64, stake int64) string {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	round, err := e.racing.CreateRound(ctx, racing.CreateRoundInput{
		ID: roundID, TenantID: tenant, TableID: "adv-racing-table", PeriodNo: periodNo, RoundNo: 1, RacerCount: 8,
		BettingOpensAt: now, BettingClosesAt: now.Add(250 * time.Millisecond), DrawAt: now.Add(700 * time.Millisecond),
	})
	if err != nil {
		t.Fatalf("racing CreateRound: %v", err)
	}
	if stake <= 0 {
		return ""
	}
	e.fund(t, tenant, "adv-user", 1_000_000)
	bet, err := e.racing.PlaceBet(ctx, racing.BetRequest{
		TenantID: tenant, UserID: "adv-user", RoundID: round.ID, Currency: "CNY", StakeMinor: stake,
		Market: racing.MarketWin, Selection: e.racingWinner(t, round.ID), IdempotencyKey: roundID + "-bet",
	})
	if err != nil {
		t.Fatalf("racing PlaceBet: %v", err)
	}
	return bet.ID
}

func (e *gameAdvanceEnv) racingWinner(t *testing.T, drawID string) string {
	t.Helper()
	ctx := context.Background()
	tx, err := e.gamePool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SET LOCAL draw.vault_access='on'`); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := tx.QueryRow(ctx, `SELECT result FROM draw_results WHERE draw_id=$1`, drawID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Racers []struct {
			ID       string `json:"id"`
			Position int    `json:"position"`
		} `json:"racers"`
	}
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	for _, racer := range result.Racers {
		if racer.Position == 1 {
			return racer.ID
		}
	}
	t.Fatal("sealed race result has no winner")
	return ""
}

// seededWindow is longer than the 250ms betting close and the 700ms draw instant in
// the seed helpers, so a pass after it must find every seeded round due.
const seededWindow = 900 * time.Millisecond

// waitDue parks the test until the seeded betting and draw windows have elapsed.
func waitDue(t *testing.T, extra time.Duration) {
	t.Helper()
	target := time.Now().Add(extra)
	for time.Now().Before(target) {
		time.Sleep(5 * time.Millisecond)
	}
}

// TestAviatorRoundAdvanceJobSettlesDueRounds is the production-caller evidence for
// aviator batch advance: a job built by newJobs drives the kernel, settles per
// configured tenant, and journals exactly one settlement per bet.
func TestAviatorRoundAdvanceJobSettlesDueRounds(t *testing.T) {
	env := newGameAdvanceEnv(t, []string{"t1", "t2"}, 7*time.Second, 9*time.Second)
	defer env.closePools()
	ctx := context.Background()

	betT1 := env.seedAviatorRound(t, "t1", "av-adv-t1", 20260101001, 10_000)
	env.seedAviatorRound(t, "t2", "av-adv-t2", 20260101001, 0)
	env.seedAviatorRound(t, "t-unconfigured", "av-adv-off", 20260101001, 0)
	racingBet := env.seedRacingRound(t, "t1", "rc-adv-other", 20260101002, 10_000)

	waitDue(t, seededWindow)
	job := env.job(t, "aviatorRoundAdvance", 7*time.Second)
	if err := job.Run(ctx); err != nil {
		t.Fatalf("aviator round advance job: %v", err)
	}
	env.logsContain(t, `"msg":"aviator round advance completed"`)
	env.logsContain(t, `"tenant_id":"t2"`)
	env.logsContain(t, `"scanned":1`)
	env.logsContain(t, `"closed":1`)
	env.logsContain(t, `"revealed":1`)
	env.logsContain(t, `"settled":1`)
	env.logsContain(t, `"bets_settled":1`)
	env.logsContain(t, `"skipped":0`)
	env.logsContain(t, `"failed":0`)

	// Both configured tenants are reached by the loop, so both seeded rounds are
	// terminal; only t1 carried a stake, so only t1 has a settlement journal.
	for _, roundID := range []string{"av-adv-t1", "av-adv-t2"} {
		tenant := "t1"
		if roundID == "av-adv-t2" {
			tenant = "t2"
		}
		if got := env.drawStatus(t, tenant, roundID); got != string(draw.StatusSettled) {
			t.Fatalf("tenant %s round %s status = %s, want %s", tenant, roundID, got, draw.StatusSettled)
		}
	}
	if got := env.betStatus(t, "aviator_bets", betT1); got != aviator.BetStatusSettled {
		t.Fatalf("t1 bet status = %s, want %s", got, aviator.BetStatusSettled)
	}
	if got := env.journalCount(t, "aviator:settle:"+betT1); got != 1 {
		t.Fatalf("t1 settlement journals = %d, want 1", got)
	}
	if got := env.drawStatus(t, "t-unconfigured", "av-adv-off"); got != string(draw.StatusBettingOpen) {
		t.Fatalf("unconfigured tenant round status = %s, want %s", got, draw.StatusBettingOpen)
	}
	if got := env.drawStatus(t, "t1", "rc-adv-other"); got != string(draw.StatusBettingOpen) {
		t.Fatalf("racing round moved by the aviator job: %s", got)
	}
	if got := env.betStatus(t, "racing_bets", racingBet); got != racing.BetStatusPlaced {
		t.Fatalf("racing bet status = %s, want %s", got, racing.BetStatusPlaced)
	}

	env.logs.Reset()
	if err := job.Run(ctx); err != nil {
		t.Fatalf("aviator round advance replay: %v", err)
	}
	env.logsContain(t, `"scanned":0`)
	if got := env.journalCount(t, "aviator:settle:"+betT1); got != 1 {
		t.Fatalf("replay duplicated the settlement journal for %s: %d", betT1, got)
	}
}

// TestRacingRoundAdvanceJobSettlesAndPays proves the same for racing and checks the
// ledger effect of the payout on the player balance.
func TestRacingRoundAdvanceJobSettlesAndPays(t *testing.T) {
	env := newGameAdvanceEnv(t, []string{"t1", "t2"}, 7*time.Second, 9*time.Second)
	defer env.closePools()
	ctx := context.Background()

	betT1 := env.seedRacingRound(t, "t1", "rc-adv-t1", 20260101001, 10_000)
	env.seedRacingRound(t, "t2", "rc-adv-t2", 20260101001, 0)
	env.seedRacingRound(t, "t-unconfigured", "rc-adv-off", 20260101001, 0)
	aviatorBet := env.seedAviatorRound(t, "t1", "av-adv-other", 20260101002, 10_000)

	before, beforeFrozen := env.balance(t, "t1", "adv-user")
	if beforeFrozen != 20_000 {
		t.Fatalf("frozen stake before the advance pass = %d, want 20000", beforeFrozen)
	}
	waitDue(t, seededWindow)
	job := env.job(t, "racingRoundAdvance", 7*time.Second)
	if err := job.Run(ctx); err != nil {
		t.Fatalf("racing round advance job: %v", err)
	}
	env.logsContain(t, `"msg":"racing round advance completed"`)
	env.logsContain(t, `"tenant_id":"t2"`)
	env.logsContain(t, `"settled":1`)
	env.logsContain(t, `"bets_settled":1`)
	env.logsContain(t, `"payout_minor":`)
	env.logsContain(t, `"failed":0`)

	for _, roundID := range []string{"rc-adv-t1", "rc-adv-t2"} {
		tenant := "t1"
		if roundID == "rc-adv-t2" {
			tenant = "t2"
		}
		if got := env.drawStatus(t, tenant, roundID); got != string(draw.StatusSettled) {
			t.Fatalf("tenant %s round %s status = %s, want %s", tenant, roundID, got, draw.StatusSettled)
		}
	}
	if got := env.betStatus(t, "racing_bets", betT1); got != racing.BetStatusSettled {
		t.Fatalf("t1 bet status = %s, want %s", got, racing.BetStatusSettled)
	}
	if got := env.journalCount(t, "racing:settle:"+betT1); got != 1 {
		t.Fatalf("t1 settlement journals = %d, want 1", got)
	}
	if got := env.drawStatus(t, "t-unconfigured", "rc-adv-off"); got != string(draw.StatusBettingOpen) {
		t.Fatalf("unconfigured tenant round status = %s, want %s", got, draw.StatusBettingOpen)
	}
	if got := env.drawStatus(t, "t1", "av-adv-other"); got != string(draw.StatusBettingOpen) {
		t.Fatalf("aviator round moved by the racing job: %s", got)
	}
	if got := env.betStatus(t, "aviator_bets", aviatorBet); got != aviator.BetStatusPlaced {
		t.Fatalf("aviator bet status = %s, want %s", got, aviator.BetStatusPlaced)
	}
	after, afterFrozen := env.balance(t, "t1", "adv-user")
	if afterFrozen != beforeFrozen-10_000 {
		t.Fatalf("frozen stake after advance = %d, want %d", afterFrozen, beforeFrozen-10_000)
	}
	if after <= before {
		t.Fatalf("available after a winning settle = %d, want more than %d", after, before)
	}

	env.logs.Reset()
	if err := job.Run(ctx); err != nil {
		t.Fatalf("racing round advance replay: %v", err)
	}
	env.logsContain(t, `"scanned":0`)
	if got := env.journalCount(t, "racing:settle:"+betT1); got != 1 {
		t.Fatalf("replay duplicated the settlement journal for %s: %d", betT1, got)
	}
}

// TestRoundAdvanceAndRefundRecoveryJobsAreRegistered proves every kernel the
// scheduler owns has a live unattended path: batch advance plus refund recovery.
func TestRoundAdvanceAndRefundRecoveryJobsAreRegistered(t *testing.T) {
	env := newGameAdvanceEnv(t, []string{"t1"}, 6*time.Second, 8*time.Second)
	defer env.closePools()
	env.job(t, "aviatorRoundAdvance", 6*time.Second)
	env.job(t, "racingRoundAdvance", 6*time.Second)
	env.job(t, "aviatorRefundRecovery", 8*time.Second)
	env.job(t, "racingRefundRecovery", 8*time.Second)
}

// TestRefundRecoveryJobsDrainCrashLeftovers proves RecoverRefunds has a production
// caller: bets stranded by a crash between the void commit and the refund are paid
// by the job, once, through the real ledger.
func TestRefundRecoveryJobsDrainCrashLeftovers(t *testing.T) {
	env := newGameAdvanceEnv(t, []string{"t1"}, 6*time.Second, 8*time.Second)
	defer env.closePools()
	ctx := context.Background()

	aviatorBet := env.seedAviatorRound(t, "t1", "av-refund", 20260201001, 10_000)
	racingBet := env.seedRacingRound(t, "t1", "rc-refund", 20260201002, 10_000)
	seeds := []struct{ table, drawID, betID, prefix string }{
		{"aviator_bets", "av-refund", aviatorBet, "aviator"},
		{"racing_bets", "rc-refund", racingBet, "racing"},
	}
	// Crash window: the void state committed, then the process died before the
	// refunds were journalled.
	for _, seed := range seeds {
		if _, err := env.gamePool.Exec(ctx,
			`UPDATE draws SET status='voided', voided_at=now(), void_reason='simulated crash'
			 WHERE tenant_id='t1' AND id=$1`, seed.drawID); err != nil {
			t.Fatal(err)
		}
		if _, err := env.gamePool.Exec(ctx, fmt.Sprintf(
			`UPDATE %s SET status='voided', refunded_at=NULL, void_requested_at=now() WHERE id=$1`, seed.table),
			seed.betID); err != nil {
			t.Fatal(err)
		}
		if got := env.journalCount(t, seed.prefix+":refund:"+seed.betID); got != 0 {
			t.Fatalf("%s refund journalled %d times before recovery, want 0", seed.prefix, got)
		}
	}

	if err := env.job(t, "aviatorRefundRecovery", 8*time.Second).Run(ctx); err != nil {
		t.Fatalf("aviator refund recovery job: %v", err)
	}
	if err := env.job(t, "racingRefundRecovery", 8*time.Second).Run(ctx); err != nil {
		t.Fatalf("racing refund recovery job: %v", err)
	}
	env.logsContain(t, `"msg":"aviator refund recovery completed"`)
	env.logsContain(t, `"recovered":1`)
	env.logsContain(t, `"msg":"racing refund recovery completed"`)

	for _, seed := range seeds {
		if got := env.betStatus(t, seed.table, seed.betID); got != "voided" {
			t.Fatalf("%s bet status = %s, want voided", seed.prefix, got)
		}
		if got := env.journalCount(t, seed.prefix+":refund:"+seed.betID); got != 1 {
			t.Fatalf("%s refund journals = %d, want 1", seed.prefix, got)
		}
		var refunded bool
		if err := env.gamePool.QueryRow(ctx,
			fmt.Sprintf(`SELECT refunded_at IS NOT NULL FROM %s WHERE id=$1`, seed.table), seed.betID).Scan(&refunded); err != nil {
			t.Fatal(err)
		}
		if !refunded {
			t.Fatalf("%s bet %s stayed unrefunded", seed.prefix, seed.betID)
		}
	}

	env.logs.Reset()
	if err := env.job(t, "aviatorRefundRecovery", 8*time.Second).Run(ctx); err != nil {
		t.Fatalf("aviator refund recovery replay: %v", err)
	}
	if err := env.job(t, "racingRefundRecovery", 8*time.Second).Run(ctx); err != nil {
		t.Fatalf("racing refund recovery replay: %v", err)
	}
	env.logsContain(t, `"recovered":0`)
	for _, seed := range seeds {
		if got := env.journalCount(t, seed.prefix+":refund:"+seed.betID); got != 1 {
			t.Fatalf("replay changed %s refund journals for %s to %d", seed.prefix, seed.betID, got)
		}
	}
}

// TestRoundAdvanceJobsSettleWhileTheSwitchIsClosed proves the production wiring
// carries the operational switch (new stakes are refused) while the jobs keep
// settling, so an admin close can never strand player money.
func TestRoundAdvanceJobsSettleWhileTheSwitchIsClosed(t *testing.T) {
	env := newGameAdvanceEnv(t, []string{"t1"}, 6*time.Second, 8*time.Second)
	defer env.closePools()
	ctx := context.Background()

	aviatorBet := env.seedAviatorRound(t, "t1", "sw-aviator", 20260210001, 10_000)
	racingBet := env.seedRacingRound(t, "t1", "sw-racing", 20260210002, 10_000)
	for _, gameID := range []string{aviator.GameID, racing.GameID} {
		if _, err := env.catalog.SetAccepting(ctx, "t1", gameID, false, "ops-1"); err != nil {
			t.Fatal(err)
		}
	}
	// The switch the gateway enforces is live on the scheduler's services too, which
	// only holds if the catalog reached the constructors newJobs uses.
	if _, err := env.aviator.PlaceBet(ctx, aviator.BetRequest{
		TenantID: "t1", UserID: "adv-user", RoundID: "sw-aviator", Currency: "CNY",
		StakeMinor: 1_000, IdempotencyKey: "sw-aviator-late",
	}); !errors.Is(err, gamecatalog.ErrNotAccepting) {
		t.Fatalf("aviator bet after the switch closed = %v, want %v", err, gamecatalog.ErrNotAccepting)
	}
	if _, err := env.racing.PlaceBet(ctx, racing.BetRequest{
		TenantID: "t1", UserID: "adv-user", RoundID: "sw-racing", Currency: "CNY", StakeMinor: 1_000,
		Market: racing.MarketWin, Selection: "racer-1", IdempotencyKey: "sw-racing-late",
	}); !errors.Is(err, gamecatalog.ErrNotAccepting) {
		t.Fatalf("racing bet after the switch closed = %v, want %v", err, gamecatalog.ErrNotAccepting)
	}

	waitDue(t, seededWindow)
	if err := env.job(t, "aviatorRoundAdvance", 6*time.Second).Run(ctx); err != nil {
		t.Fatalf("aviator advance with the switch closed: %v", err)
	}
	if err := env.job(t, "racingRoundAdvance", 6*time.Second).Run(ctx); err != nil {
		t.Fatalf("racing advance with the switch closed: %v", err)
	}
	if got := env.betStatus(t, "aviator_bets", aviatorBet); got != aviator.BetStatusSettled {
		t.Fatalf("switched-off aviator bet status = %s, want %s", got, aviator.BetStatusSettled)
	}
	if got := env.betStatus(t, "racing_bets", racingBet); got != racing.BetStatusSettled {
		t.Fatalf("switched-off racing bet status = %s, want %s", got, racing.BetStatusSettled)
	}
	if got := env.journalCount(t, "racing:settle:"+racingBet); got != 1 {
		t.Fatalf("switched-off racing settle journals = %d, want 1", got)
	}
}

// TestRoundAdvanceJobReportsFailureWithoutStoppingTheBatch mirrors the Canada28
// guarantee: one broken round is surfaced as an error naming that round while the
// healthy round in the same pass still settles.
func TestRoundAdvanceJobReportsFailureWithoutStoppingTheBatch(t *testing.T) {
	env := newGameAdvanceEnv(t, []string{"t1"}, 6*time.Second, 8*time.Second)
	defer env.closePools()
	ctx := context.Background()

	env.seedRacingRound(t, "t1", "bad-round", 20260220001, 10_000)
	goodBet := env.seedRacingRound(t, "t1", "good-round", 20260220002, 10_000)
	waitDue(t, seededWindow)
	if _, err := env.gamePool.Exec(ctx,
		`UPDATE draws SET status='draw_pending' WHERE tenant_id='t1' AND id='bad-round'`); err != nil {
		t.Fatal(err)
	}

	err := env.job(t, "racingRoundAdvance", 6*time.Second).Run(ctx)
	if err == nil || !strings.Contains(err.Error(), "bad-round") || !errors.Is(err, draw.ErrInvalidTransition) {
		t.Fatalf("racing advance error = %v, want a joined error naming bad-round", err)
	}
	env.logsContain(t, `"msg":"racing round advance completed"`)
	env.logsContain(t, `"scanned":2`)
	env.logsContain(t, `"failed":1`)
	env.logsContain(t, `"settled":1`)
	if got := env.drawStatus(t, "t1", "bad-round"); got != string(draw.StatusDrawPending) {
		t.Fatalf("broken round status = %s, want %s", got, draw.StatusDrawPending)
	}
	if got := env.drawStatus(t, "t1", "good-round"); got != string(draw.StatusSettled) {
		t.Fatalf("healthy round status = %s, want %s", got, draw.StatusSettled)
	}
	if got := env.betStatus(t, "racing_bets", goodBet); got != racing.BetStatusSettled {
		t.Fatalf("healthy bet status = %s, want %s", got, racing.BetStatusSettled)
	}
}

// TestConcurrentRoundAdvanceJobsNeverDoublePay runs two scheduler instances over
// the same rows and requires a single settlement journal per bet.
func TestConcurrentRoundAdvanceJobsNeverDoublePay(t *testing.T) {
	env := newGameAdvanceEnv(t, []string{"t1"}, 6*time.Second, 8*time.Second)
	defer env.closePools()
	ctx := context.Background()

	aviatorBet := env.seedAviatorRound(t, "t1", "conc-aviator", 20260230001, 10_000)
	racingBet := env.seedRacingRound(t, "t1", "conc-racing", 20260230002, 10_000)
	waitDue(t, seededWindow)

	aviatorJob := env.job(t, "aviatorRoundAdvance", 6*time.Second)
	racingJob := env.job(t, "racingRoundAdvance", 6*time.Second)
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = aviatorJob.Run(ctx)
		}(i)
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[2+i] = racingJob.Run(ctx)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent advance %d: %v", i, err)
		}
	}
	for _, ref := range []string{"aviator:settle:" + aviatorBet, "racing:settle:" + racingBet} {
		if got := env.journalCount(t, ref); got != 1 {
			t.Fatalf("journals for %s = %d, want exactly 1 under concurrency", ref, got)
		}
	}
	_, frozen := env.balance(t, "t1", "adv-user")
	if frozen != 0 {
		t.Fatalf("frozen stake after concurrent advance = %d, want 0", frozen)
	}
}
