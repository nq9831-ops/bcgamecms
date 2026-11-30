package main

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"bcgame/internal/responsible"

	"github.com/jackc/pgx/v5/pgxpool"
)

// schedulerResponsibleEnv carries the three isolated schemas and the service
// the responsible scheduler jobs run against.
type schedulerResponsibleEnv struct {
	ctx                         context.Context
	pool, gamePool, depositPool *pgxpool.Pool
	svc                         *responsible.Service
}

// newSchedulerResponsibleEnv builds isolated responsible/game/deposit schemas
// on the real test database, applies the responsible migration and the minimal
// game fixture the wager-facts view needs, and constructs the service with a
// CNY loss-reminder threshold of 100 minor units.
func newSchedulerResponsibleEnv(t *testing.T) *schedulerResponsibleEnv {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		base = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
	}
	suffix := fmt.Sprintf("%d_%d", os.Getpid(), time.Now().UnixNano())
	open := func(schema string) *pgxpool.Pool {
		cfg, err := pgxpool.ParseConfig(base)
		if err != nil {
			t.Fatal(err)
		}
		cfg.ConnConfig.RuntimeParams["search_path"] = schema
		pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := pool.Ping(context.Background()); err != nil {
			pool.Close()
			t.Fatalf("ping postgres at %q: %v (integration tests require a live database)", base, err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	rg := open("rg_sched_" + suffix)
	game := open("rg_sched_game_" + suffix)
	deposit := open("rg_sched_deposit_" + suffix)
	for _, s := range []struct {
		p      *pgxpool.Pool
		schema string
	}{
		{rg, "rg_sched_" + suffix},
		{game, "rg_sched_game_" + suffix},
		{deposit, "rg_sched_deposit_" + suffix},
	} {
		if _, err := s.p.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+s.schema+" CASCADE; CREATE SCHEMA "+s.schema); err != nil {
			t.Fatal(err)
		}
		schema := s.schema
		pool := s.p
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
		})
	}
	applyFile(t, rg, "../../db/responsible/migrations/001_init.sql")
	if _, err := game.Exec(context.Background(), `
		CREATE TABLE bets (id text PRIMARY KEY, tenant_id text, user_id text, round_id text, game_id text,
			table_id text, currency text, total_stake_minor bigint, total_payout_minor bigint, net_win_minor bigint,
			odds_snapshot jsonb, status smallint, placed_at timestamptz, settled_at timestamptz);
		CREATE TABLE aviator_bets (id text PRIMARY KEY, tenant_id text, user_id text, currency text, stake_minor bigint,
			payout_minor bigint, status text, created_at timestamptz, settled_at timestamptz);
		CREATE TABLE racing_bets (id text PRIMARY KEY, tenant_id text, user_id text, currency text, stake_minor bigint,
			payout_minor bigint, status text, created_at timestamptz, settled_at timestamptz);`); err != nil {
		t.Fatal(err)
	}
	applyFile(t, game, "../../db/game/migrations/016_rg_wager_facts.sql")
	svc, err := responsible.NewService(rg, game, deposit, responsible.Config{
		LossReminderMinor: map[string]int64{"CNY": 100},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &schedulerResponsibleEnv{ctx: context.Background(), pool: rg, gamePool: game, depositPool: deposit, svc: svc}
}

func applyFile(t *testing.T, pool *pgxpool.Pool, path string) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), string(body)); err != nil {
		t.Fatal(err)
	}
}

func TestApplyDueLimitJobIsIdempotent(t *testing.T) {
	env := newSchedulerResponsibleEnv(t)
	if _, err := env.pool.Exec(env.ctx, `INSERT INTO rg_limit_changes
		(id,tenant_id,user_id,currency,kind,period,value,effective_at,status,requested_by)
		VALUES ('c1','t1','u1','CNY',1,1,5000,now()-interval '1 minute',1,'u1')`); err != nil {
		t.Fatal(err)
	}
	job := responsibleLimitJob{svc: env.svc, interval: time.Minute}
	if err := job.Run(env.ctx); err != nil {
		t.Fatal(err)
	}
	if err := job.Run(env.ctx); err != nil {
		t.Fatal(err)
	}
	var status int
	if err := env.pool.QueryRow(env.ctx, `SELECT status FROM rg_limit_changes WHERE id='c1'`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != 2 {
		t.Fatalf("status=%d", status)
	}
}

func TestLossReminderScanDedupes(t *testing.T) {
	env := newSchedulerResponsibleEnv(t)
	// settled_at is now() so the fixture always belongs to the current UTC day,
	// even when the test runs inside the first hour after midnight.
	if _, err := env.gamePool.Exec(env.ctx, `INSERT INTO bets
		(id,tenant_id,user_id,round_id,game_id,table_id,currency,total_stake_minor,odds_snapshot,status,placed_at,settled_at,total_payout_minor)
		VALUES ('b1','t1','u1','rd1','dice.sicbo','tb1','CNY',1000,'{}',4,now()-interval '1 hour',now(),0)`); err != nil {
		t.Fatal(err)
	}
	job := responsibleReminderJob{svc: env.svc, interval: 5 * time.Minute}
	if err := job.Run(env.ctx); err != nil {
		t.Fatal(err)
	}
	if err := job.Run(env.ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := env.pool.QueryRow(env.ctx, `SELECT count(*) FROM rg_reminders WHERE kind='loss'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("reminders=%d", n)
	}
}

// TestNewJobsRegistersResponsibleJobs pins the production wiring: newJobs must
// register both responsible jobs with the spec §8 intervals even when the
// config predates the responsible schema key.
func TestNewJobsRegistersResponsibleJobs(t *testing.T) {
	for _, key := range []string{
		"RG_REMINDER_ONLINE_HOURS", "RG_REMINDER_LOSS", "RG_HELP_RESOURCES",
		"RG_SESSION_ACTIVE_WINDOW", "RG_HEARTBEAT_MAX_GAP",
	} {
		t.Setenv(key, "")
	}
	cfg := Config{
		Version:     1,
		DatabaseURL: "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable",
		Schemas: Schemas{
			Deposit: "deposit", Withdraw: "withdraw", Game: "game", Promo: "promo",
			Notify: "notify", Recon: "recon", Ledger: "ledger", Auth: "auth",
		},
		Intervals: Intervals{
			DepositRetry: time.Minute, SettlementSweep: time.Minute,
			BetRecovery: time.Minute, SlotRecovery: time.Minute, RoundAdvance: time.Minute,
			NotifyDispatch: time.Minute, NotifyFanout: time.Minute, Integrity: time.Hour,
			DepositSweep: time.Minute, PayoutPoll: time.Minute, KYCExpiry: time.Hour, KYCGC: time.Hour,
		},
		Tenants: []string{"t1"},
	}
	jobs, closePools, err := newJobs(context.Background(), cfg, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closePools)
	byName := make(map[string]Job, len(jobs))
	for _, job := range jobs {
		byName[job.Name()] = job
	}
	for name, want := range map[string]time.Duration{
		"rgApplyLimitChanges": time.Minute,
		"rgLossReminderScan":  5 * time.Minute,
	} {
		job, ok := byName[name]
		if !ok {
			t.Fatalf("job %s is not registered", name)
		}
		scheduled, ok := job.(intervalJob)
		if !ok {
			t.Fatalf("job %s does not report an interval", name)
		}
		if scheduled.Interval() != want {
			t.Fatalf("job %s interval = %v, want %v", name, scheduled.Interval(), want)
		}
	}
}
