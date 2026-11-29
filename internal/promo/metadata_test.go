package promo

import (
	"context"
	"testing"
	"time"
)

func TestCampaignMetadataMigrationBackfillsNameAndReplays(t *testing.T) {
	ctx := context.Background()
	pool := mustPool(t, "TEST_PROMO_DATABASE_URL", promoDSN)
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `DROP SCHEMA IF EXISTS promo CASCADE; CREATE SCHEMA promo;`); err != nil {
		t.Fatal(err)
	}
	runMigration(t, pool, "../../db/promo/migrations/001_init.sql")
	runMigration(t, pool, "../../db/promo/migrations/002_turnover_events.sql")
	env := &testEnv{store: NewStore(pool), promoPool: pool}
	now := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	seedCampaign(t, env, "t1", "legacy", CampaignTypeReload, CampaignStatusActive, 1, 500, 1,
		now.Add(-time.Hour), now.Add(time.Hour))

	runMigration(t, pool, "../../db/promo/migrations/003_campaign_metadata.sql")
	runMigration(t, pool, "../../db/promo/migrations/003_campaign_metadata.sql")

	var name, description, tag string
	if err := pool.QueryRow(ctx, `
		SELECT name,COALESCE(description,''),COALESCE(tag,'')
		FROM promo_campaigns WHERE tenant_id='t1' AND id='legacy'`).Scan(&name, &description, &tag); err != nil {
		t.Fatal(err)
	}
	if name != "legacy" || description != "" || tag != "" {
		t.Fatalf("metadata=%q/%q/%q want legacy/empty/empty", name, description, tag)
	}
}

func TestListCampaignsUsesMetadataAndFallsBackToCode(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	seedCampaign(t, env, "t1", "named", CampaignTypeReload, CampaignStatusActive, 1, 500, 1,
		now.Add(-2*time.Hour), now.Add(time.Hour))
	seedCampaign(t, env, "t1", "fallback", CampaignTypeReload, CampaignStatusActive, 1, 300, 1,
		now.Add(-time.Hour), now.Add(time.Hour))
	seedCampaign(t, env, "t2", "foreign", CampaignTypeReload, CampaignStatusActive, 1, 300, 1,
		now.Add(-time.Hour), now.Add(time.Hour))
	if _, err := env.promoPool.Exec(ctx, `
		UPDATE promo_campaigns SET name=' November reload ',description=' Claim 10% back ',tag=' RELOAD '
		WHERE tenant_id='t1' AND id='named';
		UPDATE promo_campaigns SET name='   ' WHERE tenant_id='t1' AND id='fallback'`); err != nil {
		t.Fatal(err)
	}

	views, err := env.store.ListCampaigns(ctx, "t1", "u1", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 2 {
		t.Fatalf("views=%+v want two tenant campaigns", views)
	}
	if views[0].ID != "named" || views[0].Name != "November reload" {
		t.Fatalf("named view=%+v want trimmed display name", views[0])
	}
	if views[0].Description == nil || *views[0].Description != "Claim 10% back" ||
		views[0].Tag == nil || *views[0].Tag != "RELOAD" {
		t.Fatalf("named optional metadata=%+v", views[0])
	}
	if views[1].ID != "fallback" || views[1].Name != "fallback" {
		t.Fatalf("fallback view=%+v want code as display name", views[1])
	}
	if views[1].Description != nil || views[1].Tag != nil {
		t.Fatalf("fallback optional metadata=%+v want nil", views[1])
	}
}
