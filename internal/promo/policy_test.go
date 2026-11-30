package promo

import (
	"context"
	"errors"
	"testing"
	"time"
)

type fakeClaimPolicy struct {
	calls  int
	tenant string
	user   string
	err    error
}

func (f *fakeClaimPolicy) CheckPromotionClaim(_ context.Context, tenantID, userID string) error {
	f.calls++
	f.tenant, f.user = tenantID, userID
	return f.err
}

// seedClaimableCampaign reuses the coupon-campaign fixture and then flips the
// campaign type to reload. ClaimCampaign rejects coupon-type campaigns before
// the ledger step, so a coupon-type row could never leave the pending grant
// this test resumes after a ledger outage.
func seedClaimableCampaign(t *testing.T, env *testEnv, campaignID string, rewardMinor int64) {
	t.Helper()
	seedCouponCampaign(t, env, campaignID, rewardMinor)
	if _, err := env.promoPool.Exec(context.Background(),
		`UPDATE promo_campaigns SET type=$2 WHERE id=$1`, campaignID, CampaignTypeReload); err != nil {
		t.Fatalf("make campaign %s claimable: %v", campaignID, err)
	}
}

func TestClaimCampaignPolicyRunsAfterPendingRecovery(t *testing.T) {
	env := setupPromo(t)
	seedClaimableCampaign(t, env, "rg-claim", 1000)
	policy := &fakeClaimPolicy{}
	store := env.store.WithClaimPolicy(policy)
	ctx, now := context.Background(), time.Now().UTC()

	if _, err := store.ClaimCampaign(ctx, brokenLedger(t), "t1", "u1", "rg-claim", now); err == nil {
		t.Fatal("expected ledger failure to leave a pending grant")
	}
	if policy.calls != 1 {
		t.Fatalf("calls=%d want 1", policy.calls)
	}
	if policy.tenant != "t1" || policy.user != "u1" {
		t.Fatalf("policy args=%q/%q want t1/u1", policy.tenant, policy.user)
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants WHERE status=1`); got != 1 {
		t.Fatalf("pending grants=%d want 1", got)
	}

	if _, err := store.ClaimCampaign(ctx, env.ledger, "t1", "u1", "rg-claim", now); err != nil {
		t.Fatalf("resume pending grant: %v", err)
	}
	if policy.calls != 1 {
		t.Fatalf("pending recovery must bypass policy, calls=%d", policy.calls)
	}
	if got := grantJournalCount(t, env); got != 1 {
		t.Fatalf("grant journals=%d want 1", got)
	}
}

func TestClaimCampaignRejectsWhenClaimPolicyFails(t *testing.T) {
	env := setupPromo(t)
	seedClaimableCampaign(t, env, "rg-claim", 1000)
	blocked := errors.New("blocked by policy")
	store := env.store.WithClaimPolicy(&fakeClaimPolicy{err: blocked})
	ctx, now := context.Background(), time.Now().UTC()

	_, err := store.ClaimCampaign(ctx, env.ledger, "t1", "u1", "rg-claim", now)
	if err != blocked {
		t.Fatalf("err=%v want policy error verbatim", err)
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants`); got != 0 {
		t.Fatalf("rejected claim created %d grants", got)
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_wagering`); got != 0 {
		t.Fatalf("rejected claim created %d wagering rows", got)
	}
	if got := grantJournalCount(t, env); got != 0 {
		t.Fatalf("rejected claim posted %d journals", got)
	}
}

func TestClaimCampaignWithoutPolicyUnchanged(t *testing.T) {
	env := setupPromo(t)
	seedClaimableCampaign(t, env, "rg-claim", 1000)
	ctx, now := context.Background(), time.Now().UTC()
	grant, err := env.store.WithClaimPolicy(nil).ClaimCampaign(ctx, env.ledger, "t1", "u1", "rg-claim", now)
	if err != nil || grant.Status != GrantStatusIssued {
		t.Fatalf("grant=%+v err=%v want issued", grant, err)
	}
}
