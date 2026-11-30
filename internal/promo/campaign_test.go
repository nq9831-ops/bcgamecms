package promo

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

const claimableCampaignStatus int16 = CampaignStatusActive

func seedCampaign(t *testing.T, env *testEnv, tenantID, id string, campaignType, status int16, perUserLimit int, rewardMinor, turnoverMultiple int64, startAt, endAt time.Time) {
	t.Helper()
	rules := fmt.Sprintf(`{
		"trigger":{"min_amount_minor":0,"max_amount_minor":0},
		"reward":{"calc":"fixed","fixed_minor":%d,"max_reward_minor":%d},
		"constraint":{"turnover_multiple":%d,"expire_seconds":3600}
	}`, rewardMinor, rewardMinor, turnoverMultiple)
	seedCampaignRules(t, env, tenantID, id, campaignType, status, perUserLimit, rules, startAt, endAt)
}

func seedCampaignRules(t *testing.T, env *testEnv, tenantID, id string, campaignType, status int16, perUserLimit int, rules string, startAt, endAt time.Time) {
	t.Helper()
	if _, err := env.promoPool.Exec(context.Background(), `
		INSERT INTO promo_campaigns (id,tenant_id,code,type,status,rules,per_user_limit,currency,start_at,end_at)
		VALUES ($1,$2,$1,$3,$4,$5::jsonb,$6,'CNY',$7,$8)`,
		id, tenantID, campaignType, status, rules, perUserLimit, startAt, endAt); err != nil {
		t.Fatalf("seed campaign %s: %v", id, err)
	}
}

func grantJournalCount(t *testing.T, env *testEnv) int {
	t.Helper()
	return countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals WHERE journal_no LIKE 'promo-grant:%'`)
}

func TestClaimCampaignIssuesRewardOnce(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	seedCampaign(t, env, "t1", "claim-1", CampaignTypeFirstDeposit, claimableCampaignStatus, 1, 500, 2,
		now.Add(-time.Hour), now.Add(24*time.Hour))

	grant, err := env.store.ClaimCampaign(ctx, env.ledger, "t1", "u1", "claim-1", now)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if grant.Status != GrantStatusIssued || grant.RewardMinor != 500 || grant.Currency != "CNY" ||
		grant.CampaignID != "claim-1" || grant.UserID != "u1" || grant.TenantID != "t1" {
		t.Fatalf("grant=%+v", grant)
	}
	if grant.JournalNo != "promo-grant:"+grant.ID {
		t.Fatalf("journal=%s want promo-grant:%s", grant.JournalNo, grant.ID)
	}
	if got := grant.ExpireAt.Sub(now); got != time.Hour {
		t.Fatalf("expire_at=%s want now+1h", grant.ExpireAt)
	}
	assertWagering(t, env, grant.ID, 1000, 0, WageringStatusActive)
	if got := grantJournalCount(t, env); got != 1 {
		t.Fatalf("grant journals=%d want 1", got)
	}
	available, bonus := walletBalances(t, env, "t1", "u1", "CNY")
	if available != 0 || bonus != 500 {
		t.Fatalf("available/bonus=%d/%d want 0/500", available, bonus)
	}

	if _, err := env.store.ClaimCampaign(ctx, env.ledger, "t1", "u1", "claim-1", now); !errors.Is(err, ErrAlreadyClaimed) {
		t.Fatalf("repeat claim err=%v want ErrAlreadyClaimed", err)
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants`); got != 1 {
		t.Fatalf("grants=%d want 1", got)
	}
	if got := grantJournalCount(t, env); got != 1 {
		t.Fatalf("grant journals after repeat=%d want 1", got)
	}
	available, bonus = walletBalances(t, env, "t1", "u1", "CNY")
	if available != 0 || bonus != 500 {
		t.Fatalf("after repeat available/bonus=%d/%d want 0/500", available, bonus)
	}
}

func TestClaimCampaignResumesPendingGrantAfterLedgerFailure(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	seedCampaign(t, env, "t1", "claim-retry", CampaignTypeReload, CampaignStatusActive, 1, 500, 2,
		now.Add(-time.Hour), now.Add(time.Hour))

	pending, err := env.store.ClaimCampaign(ctx, brokenLedger(t), "t1", "u1", "claim-retry", now)
	if !errors.Is(err, ErrLedgerUnavailable) || pending.ID == "" || pending.Status != GrantStatusPending {
		t.Fatalf("outage grant=%+v err=%v want pending credential and ErrLedgerUnavailable", pending, err)
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants`); got != 1 {
		t.Fatalf("pending grants=%d want 1", got)
	}

	issued, err := env.store.ClaimCampaign(ctx, env.ledger, "t1", "u1", "claim-retry", now)
	if err != nil {
		t.Fatalf("retry claim: %v", err)
	}
	if issued.ID != pending.ID || issued.Status != GrantStatusIssued {
		t.Fatalf("retry grant=%+v want same id %s and issued", issued, pending.ID)
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants`); got != 1 {
		t.Fatalf("grants after retry=%d want 1", got)
	}
	if got := grantJournalCount(t, env); got != 1 {
		t.Fatalf("grant journals=%d want 1", got)
	}
}

func TestClaimCampaignReleasesZeroWageringImmediately(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	now := time.Now().UTC()
	seedCampaign(t, env, "t1", "claim-zero", CampaignTypeReload, claimableCampaignStatus, 1, 500, 0,
		now.Add(-time.Hour), now.Add(24*time.Hour))

	grant, err := env.store.ClaimCampaign(ctx, env.ledger, "t1", "u1", "claim-zero", now)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	assertWagering(t, env, grant.ID, 0, 0, WageringStatusCompleted)
	available, bonus := walletBalances(t, env, "t1", "u1", "CNY")
	if available != 500 || bonus != 0 {
		t.Fatalf("available/bonus=%d/%d want 500/0", available, bonus)
	}
	if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 2 {
		t.Fatalf("journals=%d want grant plus release", got)
	}
}

func TestClaimCampaignHonorsPerUserLimit(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	now := time.Now().UTC()
	seedCampaign(t, env, "t1", "claim-twice", CampaignTypeReload, claimableCampaignStatus, 2, 500, 2,
		now.Add(-time.Hour), now.Add(24*time.Hour))

	first, err := env.store.ClaimCampaign(ctx, env.ledger, "t1", "u1", "claim-twice", now)
	if err != nil {
		t.Fatalf("first claim: %v", err)
	}
	second, err := env.store.ClaimCampaign(ctx, env.ledger, "t1", "u1", "claim-twice", now)
	if err != nil {
		t.Fatalf("second claim: %v", err)
	}
	if first.ID == second.ID || first.JournalNo == second.JournalNo {
		t.Fatalf("claims are not distinct: first=%+v second=%+v", first, second)
	}
	if _, err := env.store.ClaimCampaign(ctx, env.ledger, "t1", "u1", "claim-twice", now); !errors.Is(err, ErrAlreadyClaimed) {
		t.Fatalf("over-limit claim err=%v want ErrAlreadyClaimed", err)
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants`); got != 2 {
		t.Fatalf("grants=%d want 2", got)
	}
	if got := grantJournalCount(t, env); got != 2 {
		t.Fatalf("grant journals=%d want 2", got)
	}
	available, bonus := walletBalances(t, env, "t1", "u1", "CNY")
	if available != 0 || bonus != 1000 {
		t.Fatalf("available/bonus=%d/%d want 0/1000", available, bonus)
	}
	if outstanding, err := env.store.OutstandingWagering(ctx, "t1", "u1", "CNY"); err != nil || outstanding != 2000 {
		t.Fatalf("outstanding=%d err=%v want 2000", outstanding, err)
	}
}

func TestClaimCampaignRejectsIneligibleCampaigns(t *testing.T) {
	for _, tc := range []struct {
		name     string
		seed     func(t *testing.T, env *testEnv, now time.Time)
		campaign string
		want     error
	}{
		{
			name:     "missing",
			seed:     func(*testing.T, *testEnv, time.Time) {},
			campaign: "no-such-campaign",
			want:     ErrCampaignNotFound,
		},
		{
			name: "expired",
			seed: func(t *testing.T, env *testEnv, now time.Time) {
				seedCampaign(t, env, "t1", "expired", CampaignTypeFirstDeposit, claimableCampaignStatus, 1, 500, 2,
					now.Add(-2*time.Hour), now.Add(-time.Minute))
			},
			campaign: "expired",
			want:     ErrCampaignExpired,
		},
		{
			name: "not started",
			seed: func(t *testing.T, env *testEnv, now time.Time) {
				seedCampaign(t, env, "t1", "planned", CampaignTypeFirstDeposit, claimableCampaignStatus, 1, 500, 2,
					now.Add(time.Hour), now.Add(2*time.Hour))
			},
			campaign: "planned",
			want:     ErrCampaignInactive,
		},
		{
			name: "pending approval",
			seed: func(t *testing.T, env *testEnv, now time.Time) {
				seedCampaign(t, env, "t1", "pending", CampaignTypeFirstDeposit, CampaignStatusPendingApproval, 1, 500, 2,
					now.Add(-time.Hour), now.Add(time.Hour))
			},
			campaign: "pending",
			want:     ErrCampaignInactive,
		},
		{
			name: "draft",
			seed: func(t *testing.T, env *testEnv, now time.Time) {
				seedCampaign(t, env, "t1", "draft", CampaignTypeFirstDeposit, CampaignStatusDraft, 1, 500, 2,
					now.Add(-time.Hour), now.Add(time.Hour))
			},
			campaign: "draft",
			want:     ErrCampaignInactive,
		},
		{
			name: "other tenant",
			seed: func(t *testing.T, env *testEnv, now time.Time) {
				seedCampaign(t, env, "t2", "foreign", CampaignTypeFirstDeposit, claimableCampaignStatus, 1, 500, 2,
					now.Add(-time.Hour), now.Add(time.Hour))
			},
			campaign: "foreign",
			want:     ErrCampaignNotFound,
		},
		{
			name: "coupon campaign",
			seed: func(t *testing.T, env *testEnv, now time.Time) {
				seedCampaign(t, env, "t1", "coupon-only", CampaignTypeCoupon, claimableCampaignStatus, 1, 500, 2,
					now.Add(-time.Hour), now.Add(time.Hour))
			},
			campaign: "coupon-only",
			want:     ErrCampaignInactive,
		},
		{
			name: "percent reward needs a deposit",
			seed: func(t *testing.T, env *testEnv, now time.Time) {
				seedCampaignRules(t, env, "t1", "percent", CampaignTypeReload, claimableCampaignStatus, 1,
					`{"trigger":{"min_amount_minor":0,"max_amount_minor":0},
					  "reward":{"calc":"percent","percent_bp":500,"max_reward_minor":1000},
					  "constraint":{"turnover_multiple":2,"expire_seconds":3600}}`,
					now.Add(-time.Hour), now.Add(time.Hour))
			},
			campaign: "percent",
			want:     ErrCampaignInactive,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := setupPromo(t)
			now := time.Now().UTC()
			tc.seed(t, env, now)
			_, err := env.store.ClaimCampaign(context.Background(), env.ledger, "t1", "u1", tc.campaign, now)
			if !errors.Is(err, tc.want) {
				t.Fatalf("claim err=%v want %v", err, tc.want)
			}
			if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants`); got != 0 {
				t.Fatalf("rejected claim created %d grants", got)
			}
			if got := grantJournalCount(t, env); got != 0 {
				t.Fatalf("rejected claim posted %d journals", got)
			}
		})
	}
}

func TestClaimCampaignValidatesArguments(t *testing.T) {
	ctx := context.Background()
	store := NewStore(nil)
	for _, tc := range []struct{ tenant, user, campaign string }{
		{"", "u1", "c1"},
		{"t1", "", "c1"},
		{"t1", "u1", ""},
	} {
		if _, err := store.ClaimCampaign(ctx, nil, tc.tenant, tc.user, tc.campaign, time.Now()); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("args=%+v err=%v want ErrInvalidArgument", tc, err)
		}
	}
	if _, err := store.ClaimCampaign(ctx, nil, "t1", "u1", "c1", time.Now()); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("nil ledger err=%v want ErrInvalidArgument", err)
	}
}

func TestListCampaignsMapsClaimAndProgress(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	seedCampaign(t, env, "t1", "c-active", CampaignTypeFirstDeposit, claimableCampaignStatus, 1, 500, 2,
		now.Add(-2*time.Hour), now.Add(24*time.Hour))
	seedCampaign(t, env, "t1", "c-open", CampaignTypeReload, claimableCampaignStatus, 1, 300, 1,
		now.Add(-time.Hour), now.Add(48*time.Hour))
	seedCampaign(t, env, "t1", "c-ended", CampaignTypeFirstDeposit, claimableCampaignStatus, 1, 900, 2,
		now.Add(-3*time.Hour), now.Add(-time.Hour))
	seedCampaign(t, env, "t1", "c-draft", CampaignTypeFirstDeposit, CampaignStatusPendingApproval, 1, 900, 2,
		now.Add(-time.Hour), now.Add(24*time.Hour))
	seedCampaign(t, env, "t2", "c-foreign", CampaignTypeFirstDeposit, claimableCampaignStatus, 1, 900, 2,
		now.Add(-time.Hour), now.Add(24*time.Hour))

	grant, err := env.store.ClaimCampaign(ctx, env.ledger, "t1", "u1", "c-active", now)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if _, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-1", 300); err != nil {
		t.Fatalf("accrue: %v", err)
	}

	views, err := env.store.ListCampaigns(ctx, "t1", "u1", now)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(views) != 2 {
		t.Fatalf("views=%+v want two active unended campaigns", views)
	}
	active := views[0]
	if active.ID != "c-active" || active.Code != "c-active" || active.Name != active.Code {
		t.Fatalf("first view=%+v want c-active", active)
	}
	if active.Type != CampaignTypeFirstDeposit || active.Status != claimableCampaignStatus || active.Currency != "CNY" {
		t.Fatalf("first view metadata=%+v", active)
	}
	if active.RewardMinor != 500 || !active.Claimed {
		t.Fatalf("first view claim=%+v want 500 claimed", active)
	}
	if active.RequiredMinor != 1000 || active.AccruedMinor != 300 || active.WageringStatus != WageringStatusActive {
		t.Fatalf("first view progress=%+v want 1000/300/active", active)
	}
	if active.StartAt == nil || active.EndAt == nil || !active.StartAt.Equal(now.Add(-2*time.Hour)) || !active.EndAt.Equal(now.Add(24*time.Hour)) {
		t.Fatalf("first view window=%+v", active)
	}
	open := views[1]
	if open.ID != "c-open" || open.Claimed || open.RequiredMinor != 0 || open.AccruedMinor != 0 || open.WageringStatus != 0 {
		t.Fatalf("second view=%+v want unclaimed c-open", open)
	}
	if open.RewardMinor != 300 {
		t.Fatalf("second view reward=%d want 300", open.RewardMinor)
	}

	stranger, err := env.store.ListCampaigns(ctx, "t1", "u2", now)
	if err != nil {
		t.Fatalf("list stranger: %v", err)
	}
	if len(stranger) != 2 || stranger[0].Claimed || stranger[0].RequiredMinor != 0 {
		t.Fatalf("stranger views=%+v want unclaimed progress", stranger)
	}

	if _, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-2", 700); err != nil {
		t.Fatalf("accrue to completion: %v", err)
	}
	views, err = env.store.ListCampaigns(ctx, "t1", "u1", now)
	if err != nil {
		t.Fatalf("list after completion: %v", err)
	}
	if views[0].AccruedMinor != 1000 || views[0].WageringStatus != WageringStatusCompleted {
		t.Fatalf("completed progress=%+v want 1000/completed", views[0])
	}
	if grant.ID == "" {
		t.Fatal("claim returned no grant")
	}
}

func TestCampaignMetadataMigrationBackfillsLegacyName(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if _, err := env.promoPool.Exec(ctx, `
		INSERT INTO promo_campaigns (id,tenant_id,code,type,status,rules,per_user_limit,start_at,end_at)
		VALUES ('legacy','t1','legacy-code',1,3,'{}'::jsonb,1,$1,$2)`, now.Add(-time.Hour), now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	runMigration(t, env.promoPool, "../../db/promo/migrations/003_campaign_metadata.sql")
	views, err := env.store.ListCampaigns(ctx, "t1", "u1", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 || views[0].Name != "legacy-code" || views[0].Description != nil || views[0].Tag != nil {
		t.Fatalf("legacy campaign metadata = %+v", views)
	}
}

func TestListCampaignsMetadataFallbackAndTenantIsolation(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	now := time.Now().UTC()
	seedCampaign(t, env, "t1", "named", CampaignTypeReload, CampaignStatusActive, 1, 100, 1,
		now.Add(-time.Hour), now.Add(time.Hour))
	seedCampaign(t, env, "t1", "blank", CampaignTypeReload, CampaignStatusActive, 1, 100, 1,
		now.Add(-time.Hour), now.Add(time.Hour))
	seedCampaign(t, env, "t2", "foreign", CampaignTypeReload, CampaignStatusActive, 1, 100, 1,
		now.Add(-time.Hour), now.Add(time.Hour))
	if _, err := env.promoPool.Exec(ctx, `
		UPDATE promo_campaigns SET name='首存回馈',description='限时活动',tag='newbie' WHERE id='named';
		UPDATE promo_campaigns SET name='',description=NULL,tag='' WHERE id='blank';
		UPDATE promo_campaigns SET name='其他租户',description='secret',tag='private' WHERE id='foreign';`); err != nil {
		t.Fatal(err)
	}
	views, err := env.store.ListCampaigns(ctx, "t1", "u1", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 2 {
		t.Fatalf("views = %+v, want only tenant t1 campaigns", views)
	}
	byID := make(map[string]CampaignView, len(views))
	for _, view := range views {
		byID[view.ID] = view
	}
	named := byID["named"]
	if named.Name != "首存回馈" || named.Description == nil || *named.Description != "限时活动" || named.Tag == nil || *named.Tag != "newbie" {
		t.Fatalf("named metadata = %+v", named)
	}
	blank := byID["blank"]
	if blank.Name != "blank" || blank.Description != nil || blank.Tag == nil || *blank.Tag != "" {
		t.Fatalf("blank metadata = %+v", blank)
	}
}

func TestListCampaignsValidatesArguments(t *testing.T) {
	store := NewStore(nil)
	for _, tc := range []struct{ tenant, user string }{{"", "u1"}, {"t1", ""}} {
		if _, err := store.ListCampaigns(context.Background(), tc.tenant, tc.user, time.Now()); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("args=%+v err=%v want ErrInvalidArgument", tc, err)
		}
	}
}

func TestOutstandingWageringSumsActiveGrants(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	now := time.Now().UTC()
	seedCampaign(t, env, "t1", "c-reload", CampaignTypeReload, claimableCampaignStatus, 2, 500, 2,
		now.Add(-time.Hour), now.Add(24*time.Hour))
	for i := 0; i < 2; i++ {
		if _, err := env.store.ClaimCampaign(ctx, env.ledger, "t1", "u1", "c-reload", now); err != nil {
			t.Fatalf("claim %d: %v", i, err)
		}
	}

	if progress, err := env.store.WageringProgress(ctx, "t1", "u1", "CNY"); err != nil || progress.RequiredMinor != 2000 || progress.AccruedMinor != 0 {
		t.Fatalf("initial progress=%+v err=%v want 2000/0", progress, err)
	}

	for _, tc := range []struct {
		name   string
		tenant string
		user   string
		curr   string
		want   int64
	}{
		{"both active", "t1", "u1", "CNY", 2000},
		{"other currency", "t1", "u1", "USD", 0},
		{"other user", "t1", "u2", "CNY", 0},
		{"other tenant", "t2", "u1", "CNY", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := env.store.OutstandingWagering(ctx, tc.tenant, tc.user, tc.curr)
			if err != nil || got != tc.want {
				t.Fatalf("outstanding=%d err=%v want %d", got, err, tc.want)
			}
		})
	}

	if _, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-1", 300); err != nil {
		t.Fatal(err)
	}
	if got, err := env.store.OutstandingWagering(ctx, "t1", "u1", "CNY"); err != nil || got != 1700 {
		t.Fatalf("partial outstanding=%d err=%v want 1700", got, err)
	}
	if progress, err := env.store.WageringProgress(ctx, "t1", "u1", "CNY"); err != nil || progress.RequiredMinor != 2000 || progress.AccruedMinor != 300 {
		t.Fatalf("partial progress=%+v err=%v want 2000/300", progress, err)
	}
	if _, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-2", 700); err != nil {
		t.Fatal(err)
	}
	if got, err := env.store.OutstandingWagering(ctx, "t1", "u1", "CNY"); err != nil || got != 1000 {
		t.Fatalf("after first completion outstanding=%d err=%v want 1000", got, err)
	}
	if _, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-3", 1000); err != nil {
		t.Fatal(err)
	}
	if got, err := env.store.OutstandingWagering(ctx, "t1", "u1", "CNY"); err != nil || got != 0 {
		t.Fatalf("after all completions outstanding=%d err=%v want 0", got, err)
	}
	if progress, err := env.store.WageringProgress(ctx, "t1", "u1", "CNY"); err != nil || progress.RequiredMinor != 2000 || progress.AccruedMinor != 2000 {
		t.Fatalf("completed progress=%+v err=%v want 2000/2000", progress, err)
	}

	if _, err := env.store.OutstandingWagering(ctx, "t1", "u1", ""); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("empty currency err=%v want ErrInvalidArgument", err)
	}
	for _, tc := range []struct{ tenant, user string }{{"", "u1"}, {"t1", ""}} {
		if _, err := env.store.OutstandingWagering(ctx, tc.tenant, tc.user, "CNY"); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("args=%+v err=%v want ErrInvalidArgument", tc, err)
		}
	}
}
