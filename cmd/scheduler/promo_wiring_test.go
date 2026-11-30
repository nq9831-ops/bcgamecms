package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"bcgame/internal/game"
	"bcgame/internal/gamecatalog"
	"bcgame/internal/ledger"
	"bcgame/internal/promo"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestSchedulerPromoDatabaseURL(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		t.Setenv("TEST_DATABASE_URL", "")
		got, err := schedulerPromoDatabaseURL()
		if err == nil || !strings.Contains(err.Error(), "TEST_DATABASE_URL") {
			t.Fatalf("database URL = %q error = %v, want missing TEST_DATABASE_URL error", got, err)
		}
	})
	t.Run("configured", func(t *testing.T) {
		const want = "postgres://promo-test@127.0.0.1:55432/promo_test?sslmode=disable"
		t.Setenv("TEST_DATABASE_URL", want)
		got, err := schedulerPromoDatabaseURL()
		if err != nil || got != want {
			t.Fatalf("database URL = %q error = %v, want %q/nil", got, err, want)
		}
	})
}

func TestSchedulerPromoHooksMatchGateway(t *testing.T) {
	databaseURL, err := schedulerPromoDatabaseURL()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	prefix := fmt.Sprintf("sched_promo_%d", os.Getpid())
	schemas := map[string]string{
		"ledger": prefix + "_ledger", "deposit": prefix + "_deposit",
		"game": prefix + "_game", "promo": prefix + "_promo",
	}
	admin, err := newSchedulerPool(databaseURL, "public")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	for _, schema := range schemas {
		if _, err := admin.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q`, schema, schema)); err != nil {
			t.Fatalf("reset %s: %v", schema, err)
		}
	}
	t.Cleanup(func() {
		for _, schema := range schemas {
			if _, err := admin.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE`, schema)); err != nil {
				t.Errorf("cleanup %s: %v", schema, err)
			}
		}
	})

	migrations := map[string][]string{
		"ledger":  {"001_init.sql", "002_platform_subjects.sql"},
		"deposit": {"001_init.sql", "002_diffs.sql", "005_recon_indexes.sql"},
		"game":    {"001_init.sql", "002_settlements.sql", "003_tables.sql", "004_active_round_unique.sql", "007_game_catalog.sql", "012_normalize_sicbo_game_id.sql"},
		"promo":   {"001_init.sql", "002_turnover_events.sql", "003_campaign_metadata.sql"},
	}
	pools := make(map[string]*pgxpool.Pool, len(schemas))
	for domain, files := range migrations {
		pool, err := newSchedulerPool(databaseURL, schemas[domain])
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		pools[domain] = pool
		for _, file := range files {
			applySchedulerPromoMigration(t, pool, "../../db/"+domain+"/migrations/"+file)
		}
	}

	if _, err := pools["ledger"].Exec(ctx, `INSERT INTO tenants (id,name,base_currency) VALUES ('t1','scheduler promo','CNY')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pools["deposit"].Exec(ctx, `
		INSERT INTO payment_channels (id,tenant_id,code,type,currency,min_minor,max_minor)
		VALUES ('promo-channel','t1','promo-channel','bank','CNY',1,1000000);
		INSERT INTO deposit_orders
			(id,tenant_id,user_id,channel_id,amount_minor,currency,status,idempotency_key,expires_at,paid_at,created_at)
		VALUES ('promo-deposit','t1','u1','promo-channel',1000,'CNY',3,'promo-deposit-key',now()+interval '1 hour',now(),now())`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	rules := `{"trigger":{"min_amount_minor":1,"max_amount_minor":0},"reward":{"calc":"fixed","fixed_minor":500,"max_reward_minor":500},"constraint":{"turnover_multiple":2,"expire_seconds":3600}}`
	if _, err := pools["promo"].Exec(ctx, `
		INSERT INTO promo_campaigns (id,tenant_id,code,type,status,rules,per_user_limit,start_at,end_at)
		VALUES ('promo-campaign','t1','promo-campaign',2,3,$1::jsonb,1,$2,$3)`, rules, now.Add(-time.Hour), now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := pools["game"].Exec(ctx, `
		INSERT INTO game_catalog (tenant_id,game_id,name,category,rule_version,asset_key,sort_order)
		VALUES ('t1','game-1','Scheduler Promo Game','test','1.0.0','game-1',1000);
		INSERT INTO game_tables (id,tenant_id,game_id,currency,min_bet_minor,max_bet_minor,status,odds_config)
		VALUES ('promo-table','t1','game-1','CNY',1,1000000,1,'{}'::jsonb);
		INSERT INTO rounds (id,tenant_id,table_id,kind,round_no,status,lock_at)
		VALUES ('promo-round','t1','promo-table',1,1,2,now()+interval '1 hour')`); err != nil {
		t.Fatal(err)
	}

	rawConfig := fmt.Sprintf(`{"version":1,"databaseUrl":%q,"schemas":{"ledger":%q,"deposit":%q,"withdraw":%q,"game":%q,"promo":%q,"notify":%q,"recon":%q,"auth":%q},"intervals":{"depositRetry":"1m","settlementSweep":"1m","betRecovery":"1m","slotRecovery":"1m","roundAdvance":"1m","notifyDispatch":"1m","notifyFanout":"1m","integrity":"1h","depositSweep":"1m","payoutPoll":"1m","kycExpiry":"1h","kycGC":"1h"},"tenants":["t1"]}`,
		databaseURL, schemas["ledger"], schemas["deposit"], prefix+"_withdraw", schemas["game"], schemas["promo"], prefix+"_notify", prefix+"_recon", prefix+"_auth")
	cfg, err := loadConfigFromJSON([]byte(rawConfig), nil)
	if err != nil {
		t.Fatal(err)
	}
	jobs, closePools, err := newJobs(ctx, cfg, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closePools)
	byName := make(map[string]Job, len(jobs))
	for _, job := range jobs {
		byName[job.Name()] = job
	}

	if err := byName["depositRetry"].Run(ctx); err != nil {
		t.Fatalf("deposit retry: %v", err)
	}
	var grantID string
	if err := pools["promo"].QueryRow(ctx, `
		SELECT id FROM promo_grants WHERE tenant_id='t1' AND user_id='u1' AND campaign_id='promo-campaign'`).Scan(&grantID); err != nil {
		t.Fatalf("scheduler deposit retry issued no promo grant: %v", err)
	}
	ledgerStore := ledger.NewStore(pools["ledger"])
	walletID, err := ledgerStore.CreateAccount(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	available, _, _, bonusLocked, err := ledgerStore.GetBalance(ctx, walletID)
	if err != nil || available != 1000 || bonusLocked != 500 {
		t.Fatalf("after deposit available=%d bonusLocked=%d err=%v, want 1000/500", available, bonusLocked, err)
	}

	catalog, err := gamecatalog.NewStore(pools["game"], gamecatalog.Config{Schema: schemas["game"]})
	if err != nil {
		t.Fatal(err)
	}
	gameStore := game.NewStore(pools["game"], catalog)
	betID, err := gameStore.PlaceBet(ctx, ledgerStore, "t1", "u1", "promo-round", "game-1", "promo-table", "CNY", 1000, "2.00", "main.player", "player", "promo-bet")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pools["game"].Exec(ctx, `INSERT INTO bet_settlements (bet_id,tenant_id,win,payout_minor) VALUES ($1,'t1',false,0)`, betID); err != nil {
		t.Fatal(err)
	}
	if err := byName["settlementSweep"].Run(ctx); err != nil {
		t.Fatalf("settlement sweep: %v", err)
	}

	var required, accrued int64
	var wageringStatus int16
	if err := pools["promo"].QueryRow(ctx, `SELECT required_minor,accrued_minor,status FROM promo_wagering WHERE grant_id=$1`, grantID).
		Scan(&required, &accrued, &wageringStatus); err != nil {
		t.Fatal(err)
	}
	if required != 1000 || accrued != 1000 || wageringStatus != promo.WageringStatusCompleted {
		t.Fatalf("scheduler wagering = %d/%d/%d, want 1000/1000/completed", required, accrued, wageringStatus)
	}
	var events int
	if err := pools["promo"].QueryRow(ctx, `SELECT count(*) FROM promo_turnover_events WHERE tenant_id='t1' AND bet_id=$1`, betID).Scan(&events); err != nil || events != 1 {
		t.Fatalf("turnover events = %d err=%v, want 1", events, err)
	}
	available, _, _, bonusLocked, err = ledgerStore.GetBalance(ctx, walletID)
	if err != nil || available != 500 || bonusLocked != 0 {
		t.Fatalf("after settlement available=%d bonusLocked=%d err=%v, want 500/0", available, bonusLocked, err)
	}
}

func applySchedulerPromoMigration(t *testing.T, pool *pgxpool.Pool, path string) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read migration %s: %v", path, err)
	}
	if _, err := pool.Exec(context.Background(), string(body)); err != nil {
		t.Fatalf("apply migration %s: %v", path, err)
	}
}

func schedulerPromoDatabaseURL() (string, error) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		return "", errors.New("TEST_DATABASE_URL is required")
	}
	return databaseURL, nil
}
