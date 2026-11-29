package promo

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"bcgame/internal/ledger"
)

const (
	promoDSN       = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=promo"
	promoLedgerDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=public_promo"
	promoDownDSN   = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=promo_ledger_down"
)

func mustPool(t *testing.T, envName, fallback string) *pgxpool.Pool {
	t.Helper()
	dsn := fallback
	if value := os.Getenv(envName); value != "" {
		dsn = value
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatalf("postgres pool: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		pool.Close()
		t.Fatalf("postgres ping: %v", err)
	}
	return pool
}

func runMigration(t *testing.T, pool *pgxpool.Pool, path string) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read migration %s: %v", path, err)
	}
	if _, err := pool.Exec(context.Background(), string(body)); err != nil {
		t.Fatalf("apply migration %s: %v", path, err)
	}
}

type testEnv struct {
	store      *Store
	promoPool  *pgxpool.Pool
	ledgerPool *pgxpool.Pool
	ledger     *ledger.Store
}

func setupPromo(t *testing.T) *testEnv {
	t.Helper()
	ctx := context.Background()
	promoPool := mustPool(t, "TEST_PROMO_DATABASE_URL", promoDSN)
	t.Cleanup(promoPool.Close)
	ledgerPool := mustPool(t, "TEST_LEDGER_DATABASE_URL", promoLedgerDSN)
	t.Cleanup(ledgerPool.Close)

	for _, schema := range []string{"promo", "public_promo", "promo_ledger_down"} {
		if _, err := promoPool.Exec(ctx, fmt.Sprintf("DROP SCHEMA IF EXISTS %s CASCADE; CREATE SCHEMA %s;", schema, schema)); err != nil {
			t.Fatalf("reset schema %s: %v", schema, err)
		}
	}

	runMigration(t, promoPool, "../../db/promo/migrations/001_init.sql")
	runMigration(t, promoPool, "../../db/promo/migrations/002_turnover_events.sql")
	runMigration(t, promoPool, "../../db/promo/migrations/003_campaign_metadata.sql")
	runMigration(t, promoPool, "../../db/promo/migrations/003_campaign_metadata.sql")
	runMigration(t, ledgerPool, "../../db/ledger/migrations/001_init.sql")
	runMigration(t, ledgerPool, "../../db/ledger/migrations/002_platform_subjects.sql")
	if _, err := ledgerPool.Exec(ctx, `
INSERT INTO tenants (id, name, base_currency) VALUES ('t1', 'promo-test', 'CNY');
INSERT INTO tenants (id, name, base_currency) VALUES ('t2', 'promo-test-2', 'CNY');
`); err != nil {
		t.Fatalf("seed promo ledger: %v", err)
	}

	return &testEnv{
		store:      NewStore(promoPool),
		promoPool:  promoPool,
		ledgerPool: ledgerPool,
		ledger:     ledger.NewStore(ledgerPool),
	}
}

func brokenLedger(t *testing.T) *ledger.Store {
	t.Helper()
	pool := mustPool(t, "", promoDownDSN)
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS promo_ledger_down CASCADE; CREATE SCHEMA promo_ledger_down;"); err != nil {
		t.Fatalf("reset broken ledger schema: %v", err)
	}
	return ledger.NewStore(pool)
}

func countRows(t *testing.T, pool *pgxpool.Pool, query string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), query).Scan(&count); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	return count
}

func TestMigrationApplies(t *testing.T) {
	setupPromo(t)
}

func seedFirstCampaign(t *testing.T, env *testEnv, minAmountMinor, rewardMinor, turnoverMultiple int64) {
	t.Helper()
	rules := fmt.Sprintf(`{
		"trigger":{"min_amount_minor":%d,"max_amount_minor":0},
		"reward":{"calc":"fixed","fixed_minor":%d,"max_reward_minor":%d},
		"constraint":{"turnover_multiple":%d,"expire_seconds":3600}
	}`, minAmountMinor, rewardMinor, rewardMinor, turnoverMultiple)
	now := time.Now().UTC()
	_, err := env.promoPool.Exec(context.Background(), `
		INSERT INTO promo_campaigns
			(id, tenant_id, code, type, status, rules, per_user_limit, start_at, end_at)
		VALUES ('first-campaign', 't1', 'first-campaign', 1, 3, $1::jsonb, 1, $2, $3)`,
		rules, now.Add(-time.Hour), now.Add(24*time.Hour))
	if err != nil {
		t.Fatalf("seed first campaign: %v", err)
	}
}

func seedCouponCampaign(t *testing.T, env *testEnv, campaignID string, rewardMinor int64) {
	t.Helper()
	rules := fmt.Sprintf(`{
		"trigger":{"min_amount_minor":0,"max_amount_minor":0},
		"reward":{"calc":"fixed","fixed_minor":%d,"max_reward_minor":%d},
		"constraint":{"turnover_multiple":2,"expire_seconds":3600}
	}`, rewardMinor, rewardMinor)
	now := time.Now().UTC()
	_, err := env.promoPool.Exec(context.Background(), `
		INSERT INTO promo_campaigns
			(id, tenant_id, code, type, status, rules, per_user_limit, start_at, end_at)
		VALUES ($1, 't1', $1, 3, 3, $2::jsonb, 1, $3, $4)`,
		campaignID, rules, now.Add(-time.Hour), now.Add(24*time.Hour))
	if err != nil {
		t.Fatalf("seed coupon campaign: %v", err)
	}
	_, err = env.promoPool.Exec(context.Background(), `
		INSERT INTO promo_coupons (id,tenant_id,campaign_id,code,expire_at)
		VALUES ('coupon-1','t1',$1,'WELCOME',now()+interval '1 day'),
			('coupon-expired','t1',$1,'EXPIRED',now()+interval '1 day')`, campaignID)
	if err != nil {
		t.Fatalf("seed coupons: %v", err)
	}
}

func seedReloadCampaign(t *testing.T, env *testEnv, perUserLimit int, rewardMinor, turnoverMultiple int64) {
	t.Helper()
	rules := fmt.Sprintf(`{
		"trigger":{"min_amount_minor":1,"max_amount_minor":0},
		"reward":{"calc":"fixed","fixed_minor":%d,"max_reward_minor":%d},
		"constraint":{"turnover_multiple":%d,"expire_seconds":3600}
	}`, rewardMinor, rewardMinor, turnoverMultiple)
	now := time.Now().UTC()
	_, err := env.promoPool.Exec(context.Background(), `
		INSERT INTO promo_campaigns
			(id, tenant_id, code, type, status, rules, per_user_limit, start_at, end_at)
		VALUES ('reload-campaign', 't1', 'reload-campaign', 2, 3, $1::jsonb, $2, $3, $4)`,
		rules, perUserLimit, now.Add(-time.Hour), now.Add(24*time.Hour))
	if err != nil {
		t.Fatalf("seed reload campaign: %v", err)
	}
}
