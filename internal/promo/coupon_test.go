package promo

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
)

func TestRedeemCouponRejectsDuplicate(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedCouponCampaign(t, env, "c1", 50)
	grant, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u1", "WELCOME")
	if err != nil {
		t.Fatal(err)
	}
	if grant.Status != GrantStatusIssued {
		t.Fatalf("grant=%+v", grant)
	}
	current, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u1", "WELCOME")
	if !errors.Is(err, ErrCouponAlreadyRedeemed) {
		t.Fatalf("duplicate err=%v want ErrCouponAlreadyRedeemed", err)
	}
	if current.ID != grant.ID || current.Status != GrantStatusIssued {
		t.Fatalf("duplicate grant=%+v want current grant %+v", current, grant)
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants`); got != 1 {
		t.Fatalf("grants=%d want 1", got)
	}
	if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 1 {
		t.Fatalf("journals=%d want 1", got)
	}
}

func TestRedeemCouponRejectsExpired(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedCouponCampaign(t, env, "c1", 50)
	if _, err := env.promoPool.Exec(ctx, `UPDATE promo_coupons SET expire_at=now()-interval '1 second' WHERE code='EXPIRED'`); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u1", "EXPIRED"); !errors.Is(err, ErrCouponExpired) {
		t.Fatalf("expired err=%v want ErrCouponExpired", err)
	}
	var status int16
	if err := env.promoPool.QueryRow(ctx, `SELECT status FROM promo_coupons WHERE code='EXPIRED'`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != CouponStatusExpired {
		t.Fatalf("status=%d want %d", status, CouponStatusExpired)
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants`); got != 0 {
		t.Fatalf("expired coupon created %d grants", got)
	}
}

func TestRedeemCouponRejectsExpiryDuringAdvisoryLockWait(t *testing.T) {
	for _, tt := range []struct {
		name       string
		expireSQL  string
		wantErr    error
		wantStatus int16
	}{
		{
			name:       "coupon expires",
			expireSQL:  `UPDATE promo_coupons SET expire_at=clock_timestamp() WHERE id='coupon-1'`,
			wantErr:    ErrCouponExpired,
			wantStatus: CouponStatusExpired,
		},
		{
			name:       "campaign ends",
			expireSQL:  `UPDATE promo_campaigns SET end_at=clock_timestamp() WHERE id='c1'`,
			wantErr:    ErrCampaignNotActive,
			wantStatus: CouponStatusUnused,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := setupPromo(t)
			seedCouponCampaign(t, env, "c1", 50)
			grant, err, _ := redeemCouponAfterAdvisoryLockWait(t, env, func() {
				if _, err := env.promoPool.Exec(context.Background(), tt.expireSQL); err != nil {
					t.Fatalf("expire while redemption waits: %v", err)
				}
			})
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("err=%v want %v", err, tt.wantErr)
			}
			if grant.ID != "" {
				t.Errorf("grant=%+v want no grant", grant)
			}
			var status int16
			var userID *string
			var redeemedAt *time.Time
			if err := env.promoPool.QueryRow(context.Background(), `
				SELECT status,user_id,redeemed_at FROM promo_coupons WHERE id='coupon-1'`).
				Scan(&status, &userID, &redeemedAt); err != nil {
				t.Fatal(err)
			}
			if status != tt.wantStatus || userID != nil || redeemedAt != nil {
				t.Errorf("coupon status=%d user=%v redeemed_at=%v want status=%d, unoccupied", status, userID, redeemedAt, tt.wantStatus)
			}
			if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants`); got != 0 {
				t.Errorf("grants=%d want 0", got)
			}
			if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 0 {
				t.Errorf("journals=%d want 0", got)
			}
		})
	}
}

func TestRedeemCouponRedeemedAtAfterAdvisoryLockWait(t *testing.T) {
	env := setupPromo(t)
	seedCouponCampaign(t, env, "c1", 50)
	grant, err, releaseAt := redeemCouponAfterAdvisoryLockWait(t, env, func() {})
	if err != nil || grant.Status != GrantStatusIssued {
		t.Fatalf("grant=%+v err=%v want issued grant", grant, err)
	}
	var redeemedAt *time.Time
	if err := env.promoPool.QueryRow(context.Background(), `
		SELECT redeemed_at FROM promo_coupons WHERE id='coupon-1'`).Scan(&redeemedAt); err != nil {
		t.Fatal(err)
	}
	if redeemedAt == nil || redeemedAt.Before(releaseAt) {
		t.Fatalf("redeemed_at=%v want timestamp at or after advisory lock release %v", redeemedAt, releaseAt)
	}
}

func TestRedeemCouponRejectsOtherUser(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedCouponCampaign(t, env, "c1", 50)
	if _, err := env.promoPool.Exec(ctx, `UPDATE promo_coupons SET user_id='u1' WHERE id='coupon-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u2", "WELCOME"); !errors.Is(err, ErrCouponNotAssigned) {
		t.Fatalf("other user err=%v want ErrCouponNotAssigned", err)
	}
	var userID *string
	var status int16
	if err := env.promoPool.QueryRow(ctx, `SELECT user_id,status FROM promo_coupons WHERE id='coupon-1'`).Scan(&userID, &status); err != nil {
		t.Fatal(err)
	}
	if userID == nil || *userID != "u1" || status != CouponStatusUnused {
		t.Fatalf("coupon user=%v status=%d", userID, status)
	}
}

func TestRedeemCouponRejectsInvalidArguments(t *testing.T) {
	for _, tt := range []struct {
		name, tenant, user, code string
		nilLedger                bool
	}{
		{"empty tenant", "", "u1", "WELCOME", false},
		{"empty user", "t1", "", "WELCOME", false},
		{"empty code", "t1", "u1", "", false},
		{"nil ledger", "t1", "u1", "WELCOME", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.nilLedger {
				store := NewStore(nil)
				if _, err := store.RedeemCoupon(context.Background(), nil, tt.tenant, tt.user, tt.code); !errors.Is(err, ErrInvalidArgument) {
					t.Fatalf("err=%v want ErrInvalidArgument", err)
				}
				return
			}
			env := setupPromo(t)
			if _, err := env.store.RedeemCoupon(context.Background(), env.ledger, tt.tenant, tt.user, tt.code); !errors.Is(err, ErrInvalidArgument) {
				t.Fatalf("err=%v want ErrInvalidArgument", err)
			}
		})
	}
}

func TestRedeemCouponMissingAndTenantIsolation(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedCouponCampaign(t, env, "c1", 50)
	for _, tenant := range []string{"t1", "t2"} {
		code := "MISSING"
		if tenant == "t2" {
			code = "WELCOME"
		}
		if _, err := env.store.RedeemCoupon(ctx, env.ledger, tenant, "u1", code); !errors.Is(err, ErrCouponNotFound) {
			t.Fatalf("tenant=%s code=%s err=%v want ErrCouponNotFound", tenant, code, err)
		}
	}
	if _, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u1", "WELCOME"); err != nil {
		t.Fatalf("cross-tenant attempt poisoned coupon: %v", err)
	}
}

func TestRedeemCouponRequiresActiveCouponCampaignAtDatabaseTime(t *testing.T) {
	for _, tt := range []struct {
		name       string
		status     int16
		typeID     int16
		start, end string
	}{
		{"draft", 1, 3, "-1 hour", "1 day"},
		{"pending approval", 2, 3, "-1 hour", "1 day"},
		{"paused", 4, 3, "-1 hour", "1 day"},
		{"ended", 5, 3, "-1 hour", "1 day"},
		{"rejected", 6, 3, "-1 hour", "1 day"},
		{"wrong type", 3, 1, "-1 hour", "1 day"},
		{"future", 3, 3, "1 hour", "2 hours"},
		{"out of window", 3, 3, "-2 hours", "-1 hour"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := setupPromo(t)
			ctx := context.Background()
			seedCouponCampaign(t, env, "c1", 50)
			if _, err := env.promoPool.Exec(ctx, `
				UPDATE promo_campaigns SET status=$1,type=$2,
					start_at=now()+$3::interval,end_at=now()+$4::interval
				WHERE id='c1'`, tt.status, tt.typeID, tt.start, tt.end); err != nil {
				t.Fatal(err)
			}
			if _, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u1", "WELCOME"); !errors.Is(err, ErrCampaignNotActive) {
				t.Fatalf("err=%v want ErrCampaignNotActive", err)
			}
			if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_coupons WHERE status=1`); got != 2 {
				t.Fatalf("unused coupons=%d want 2", got)
			}
		})
	}
}

func TestRedeemCouponPublicOccupancyAndSnapshot(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedCouponCampaign(t, env, "c1", 50)
	grant, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u1", "WELCOME")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ulid.ParseStrict(grant.ID); err != nil {
		t.Fatalf("grant id is not ULID: %q: %v", grant.ID, err)
	}
	if grant.TenantID != "t1" || grant.UserID != "u1" || grant.CampaignID != "c1" || grant.CouponID == nil || *grant.CouponID != "coupon-1" || grant.RewardMinor != 50 || grant.Currency != "CNY" || grant.Status != GrantStatusIssued {
		t.Fatalf("grant=%+v", grant)
	}
	if grant.IdempotencyKey != "promo:coupon:coupon-1:c1" || grant.JournalNo != "promo-grant:"+grant.ID {
		t.Fatalf("keys=%+v", grant)
	}
	if grant.IssuedAt == nil || grant.ExpireAt.IsZero() {
		t.Fatalf("timestamps=%+v", grant)
	}
	var userID *string
	var status int16
	var redeemedAt *time.Time
	if err := env.promoPool.QueryRow(ctx, `SELECT user_id,status,redeemed_at FROM promo_coupons WHERE id='coupon-1'`).Scan(&userID, &status, &redeemedAt); err != nil {
		t.Fatal(err)
	}
	if userID == nil || *userID != "u1" || status != CouponStatusUsed || redeemedAt == nil {
		t.Fatalf("coupon user=%v status=%d redeemed_at=%v", userID, status, redeemedAt)
	}
	if !grant.ExpireAt.Equal(redeemedAt.Add(time.Hour)) {
		t.Fatalf("expire_at=%s want redeemed snapshot %s", grant.ExpireAt, redeemedAt.Add(time.Hour))
	}
	var required int64
	var wageringStatus int16
	if err := env.promoPool.QueryRow(ctx, `SELECT required_minor,status FROM promo_wagering WHERE grant_id=$1`, grant.ID).Scan(&required, &wageringStatus); err != nil {
		t.Fatal(err)
	}
	if required != 100 || wageringStatus != 1 {
		t.Fatalf("required=%d status=%d want 100,1", required, wageringStatus)
	}
	if _, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u2", "WELCOME"); !errors.Is(err, ErrCouponNotAssigned) {
		t.Fatalf("second user err=%v want ErrCouponNotAssigned", err)
	}
}

func TestRedeemCouponLedgerDownThenRetry(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedCouponCampaign(t, env, "c1", 50)
	pending, err := env.store.RedeemCoupon(ctx, brokenLedger(t), "t1", "u1", "WELCOME")
	if !errors.Is(err, ErrLedgerUnavailable) {
		t.Fatalf("outage grant=%+v err=%v want ErrLedgerUnavailable", pending, err)
	}
	if pending.ID == "" || pending.Status != GrantStatusPending || pending.IdempotencyKey != "promo:coupon:coupon-1:c1" {
		t.Fatalf("pending=%+v", pending)
	}
	var couponStatus int16
	var redeemedAt *time.Time
	if err := env.promoPool.QueryRow(ctx, `SELECT status,redeemed_at FROM promo_coupons WHERE id='coupon-1'`).Scan(&couponStatus, &redeemedAt); err != nil {
		t.Fatal(err)
	}
	if couponStatus != CouponStatusUsed || redeemedAt == nil {
		t.Fatalf("coupon status=%d redeemed_at=%v", couponStatus, redeemedAt)
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants WHERE status=1`); got != 1 {
		t.Fatalf("pending grants=%d want 1", got)
	}
	if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 0 {
		t.Fatalf("outage journals=%d want 0", got)
	}
	issued, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u1", "WELCOME")
	if err != nil {
		t.Fatal(err)
	}
	if issued.ID != pending.ID || issued.Status != GrantStatusIssued || issued.IssuedAt == nil {
		t.Fatalf("retry=%+v want issuance of %+v", issued, pending)
	}
	if current, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u1", "WELCOME"); !errors.Is(err, ErrCouponAlreadyRedeemed) || current.ID != pending.ID {
		t.Fatalf("third grant=%+v err=%v want ErrCouponAlreadyRedeemed", current, err)
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants`); got != 1 {
		t.Fatalf("grants=%d want 1", got)
	}
	if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 1 {
		t.Fatalf("journals=%d want 1", got)
	}
	if got := countRowsArgs(t, env.ledgerPool, `SELECT count(*) FROM ledger_postings`); got != 2 {
		t.Fatalf("postings=%d want 2", got)
	}
}

func TestRedeemCouponPendingRecoveryIgnoresEndedCampaignAndCouponExpiry(t *testing.T) {
	for _, tt := range []struct {
		name     string
		campaign bool
		coupon   bool
	}{
		{"campaign ended", true, false},
		{"coupon expired by time", false, true},
		{"campaign ended and coupon expired by time", true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := setupPromo(t)
			ctx := context.Background()
			seedCouponCampaign(t, env, "c1", 50)
			pending, err := env.store.RedeemCoupon(ctx, brokenLedger(t), "t1", "u1", "WELCOME")
			if !errors.Is(err, ErrLedgerUnavailable) {
				t.Fatalf("outage err=%v", err)
			}
			if tt.campaign {
				if _, err := env.promoPool.Exec(ctx, `UPDATE promo_campaigns SET status=5,end_at=now()-interval '1 hour',start_at=now()-interval '2 hours' WHERE id='c1'`); err != nil {
					t.Fatal(err)
				}
			}
			if tt.coupon {
				if _, err := env.promoPool.Exec(ctx, `UPDATE promo_coupons SET expire_at=now()-interval '1 second' WHERE id='coupon-1'`); err != nil {
					t.Fatal(err)
				}
			}
			issued, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u1", "WELCOME")
			if err != nil || issued.ID != pending.ID || issued.Status != GrantStatusIssued {
				t.Fatalf("recovery=%+v err=%v", issued, err)
			}
			if _, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u2", "WELCOME"); !errors.Is(err, ErrCouponNotAssigned) {
				t.Fatalf("other user err=%v want ErrCouponNotAssigned", err)
			}
		})
	}
}

func TestRedeemCouponRejectsIssuedReclaimedAndMissingGrants(t *testing.T) {
	for _, state := range []string{"issued", "reclaimed", "missing"} {
		t.Run(state, func(t *testing.T) {
			env := setupPromo(t)
			ctx := context.Background()
			seedCouponCampaign(t, env, "c1", 50)
			grant, err := env.store.RedeemCoupon(ctx, brokenLedger(t), "t1", "u1", "WELCOME")
			if !errors.Is(err, ErrLedgerUnavailable) {
				t.Fatalf("outage err=%v", err)
			}
			switch state {
			case "issued":
				if _, err := env.promoPool.Exec(ctx, `UPDATE promo_grants SET status=2,issued_at=now() WHERE id=$1`, grant.ID); err != nil {
					t.Fatal(err)
				}
			case "reclaimed":
				if _, err := env.promoPool.Exec(ctx, `UPDATE promo_grants SET status=3 WHERE id=$1`, grant.ID); err != nil {
					t.Fatal(err)
				}
			case "missing":
				if _, err := env.promoPool.Exec(ctx, `DELETE FROM promo_wagering WHERE grant_id=$1`, grant.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := env.promoPool.Exec(ctx, `DELETE FROM promo_grants WHERE id=$1`, grant.ID); err != nil {
					t.Fatal(err)
				}
			}
			got, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u1", "WELCOME")
			if !errors.Is(err, ErrCouponAlreadyRedeemed) {
				t.Fatalf("state=%s grant=%+v err=%v want ErrCouponAlreadyRedeemed", state, got, err)
			}
			if state != "missing" {
				wantStatus := GrantStatusIssued
				if state == "reclaimed" {
					wantStatus = GrantStatusReclaimed
				}
				if got.ID != grant.ID || got.Status != wantStatus {
					t.Fatalf("state=%s grant=%+v original=%+v", state, got, grant)
				}
			}
			if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 0 {
				t.Fatalf("state=%s journals=%d want 0", state, got)
			}
		})
	}
}

func TestRedeemCouponPerUserLimitAcrossTwoCoupons(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedCouponCampaign(t, env, "c1", 50)
	if _, err := env.promoPool.Exec(ctx, `INSERT INTO promo_coupons (id,tenant_id,campaign_id,code,expire_at) VALUES ('coupon-2','t1','c1','SECOND',now()+interval '1 day')`); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u1", "WELCOME"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u1", "SECOND"); !errors.Is(err, ErrUserLimitReached) {
		t.Fatalf("second coupon err=%v want ErrUserLimitReached", err)
	}
	var status int16
	var userID *string
	if err := env.promoPool.QueryRow(ctx, `SELECT status,user_id FROM promo_coupons WHERE id='coupon-2'`).Scan(&status, &userID); err != nil {
		t.Fatal(err)
	}
	if status != CouponStatusUnused || userID != nil {
		t.Fatalf("rejected coupon status=%d user=%v", status, userID)
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants`); got != 1 {
		t.Fatalf("grants=%d want 1", got)
	}
	if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 1 {
		t.Fatalf("journals=%d want 1", got)
	}
}

func TestRedeemCouponConcurrentCouponsRespectPerUserLimit(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedCouponCampaign(t, env, "c1", 50)
	if _, err := env.promoPool.Exec(ctx, `INSERT INTO promo_coupons (id,tenant_id,campaign_id,code,expire_at) VALUES ('coupon-2','t1','c1','SECOND',now()+interval '1 day')`); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	type result struct {
		grant Grant
		err   error
	}
	results := make(chan result, 2)
	var wg sync.WaitGroup
	for _, code := range []string{"WELCOME", "SECOND"} {
		wg.Add(1)
		go func(code string) {
			defer wg.Done()
			<-start
			grant, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u1", code)
			results <- result{grant, err}
		}(code)
	}
	close(start)
	wg.Wait()
	close(results)
	var successes, limits int
	for res := range results {
		if res.err == nil && res.grant.Status == GrantStatusIssued {
			successes++
		} else if errors.Is(res.err, ErrUserLimitReached) {
			limits++
		} else {
			t.Fatalf("grant=%+v err=%v", res.grant, res.err)
		}
	}
	if successes != 1 || limits != 1 {
		t.Fatalf("successes=%d limits=%d", successes, limits)
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants`); got != 1 {
		t.Fatalf("grants=%d want 1", got)
	}
	if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 1 {
		t.Fatalf("journals=%d want 1", got)
	}
}

func TestRedeemCouponConcurrentPublicRedemption(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedCouponCampaign(t, env, "c1", 50)
	start := make(chan struct{})
	type result struct {
		user  string
		grant Grant
		err   error
	}
	results := make(chan result, 2)
	var wg sync.WaitGroup
	for _, userID := range []string{"u1", "u2"} {
		wg.Add(1)
		go func(userID string) {
			defer wg.Done()
			<-start
			grant, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", userID, "WELCOME")
			results <- result{userID, grant, err}
		}(userID)
	}
	close(start)
	wg.Wait()
	close(results)
	var winner string
	var grantID string
	for res := range results {
		if res.err == nil {
			if winner != "" || res.grant.Status != GrantStatusIssued {
				t.Fatalf("multiple or invalid successes: %+v", res)
			}
			winner, grantID = res.user, res.grant.ID
		} else if !errors.Is(res.err, ErrCouponNotAssigned) {
			t.Fatalf("user=%s grant=%+v err=%v want ErrCouponNotAssigned", res.user, res.grant, res.err)
		}
	}
	if winner == "" || grantID == "" {
		t.Fatal("public coupon had no winner")
	}
	var owner *string
	var status int16
	if err := env.promoPool.QueryRow(ctx, `SELECT user_id,status FROM promo_coupons WHERE id='coupon-1'`).Scan(&owner, &status); err != nil {
		t.Fatal(err)
	}
	if owner == nil || *owner != winner || status != CouponStatusUsed {
		t.Fatalf("winner=%s owner=%v status=%d", winner, owner, status)
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants`); got != 1 {
		t.Fatalf("grants=%d want 1", got)
	}
	if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 1 {
		t.Fatalf("journals=%d want 1", got)
	}
}

func TestRedeemCouponCampaignCurrencySnapshot(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedCouponCampaign(t, env, "c1", 50)
	if _, err := env.promoPool.Exec(ctx, `UPDATE promo_campaigns SET currency='USD' WHERE id='c1'`); err != nil {
		t.Fatal(err)
	}
	pending, err := env.store.RedeemCoupon(ctx, brokenLedger(t), "t1", "u1", "WELCOME")
	if !errors.Is(err, ErrLedgerUnavailable) || pending.Currency != "USD" {
		t.Fatalf("pending=%+v err=%v", pending, err)
	}
	if _, err := env.promoPool.Exec(ctx, `UPDATE promo_campaigns SET currency='CNY' WHERE id='c1'`); err != nil {
		t.Fatal(err)
	}
	issued, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u1", "WELCOME")
	if err != nil || issued.ID != pending.ID || issued.Currency != "USD" {
		t.Fatalf("issued=%+v err=%v want original USD snapshot", issued, err)
	}
	var grantCurrency, journalCurrency string
	if err := env.promoPool.QueryRow(ctx, `SELECT currency FROM promo_grants WHERE id=$1`, issued.ID).Scan(&grantCurrency); err != nil {
		t.Fatal(err)
	}
	if err := env.ledgerPool.QueryRow(ctx, `SELECT currency FROM ledger_journals WHERE journal_no=$1`, issued.JournalNo).Scan(&journalCurrency); err != nil {
		t.Fatal(err)
	}
	if grantCurrency != "USD" || journalCurrency != "USD" {
		t.Fatalf("grant currency=%s journal currency=%s want USD", grantCurrency, journalCurrency)
	}
	if got := countRowsArgs(t, env.ledgerPool, `SELECT count(*) FROM ledger_accounts WHERE owner_type=1 AND user_id='u1' AND currency='USD'`); got != 1 {
		t.Fatalf("USD wallets=%d want 1", got)
	}
	if got := countRowsArgs(t, env.ledgerPool, `SELECT count(*) FROM ledger_accounts WHERE owner_type=1 AND user_id='u1' AND currency='CNY'`); got != 0 {
		t.Fatalf("unexpected CNY wallets=%d", got)
	}
}

func TestRedeemCouponInvalidRulesRollback(t *testing.T) {
	for _, tt := range []struct {
		name  string
		rules string
	}{
		{"invalid rule object", `{"reward":{"calc":"unknown"},"constraint":{"expire_seconds":60}}`},
		{"percent coupon", `{"trigger":{"min_amount_minor":0},"reward":{"calc":"percent","percent_bp":100,"max_reward_minor":100},"constraint":{"turnover_multiple":1,"expire_seconds":60}}`},
		{"wagering overflow", `{"trigger":{"min_amount_minor":0},"reward":{"calc":"fixed","fixed_minor":9223372036854775807,"max_reward_minor":9223372036854775807},"constraint":{"turnover_multiple":2,"expire_seconds":60}}`},
		{"expiry duration overflow", `{"trigger":{"min_amount_minor":0},"reward":{"calc":"fixed","fixed_minor":10,"max_reward_minor":10},"constraint":{"turnover_multiple":1,"expire_seconds":9223372036854775807}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := setupPromo(t)
			ctx := context.Background()
			seedCouponCampaign(t, env, "c1", 50)
			if _, err := env.promoPool.Exec(ctx, `UPDATE promo_campaigns SET rules=$1::jsonb WHERE id='c1'`, tt.rules); err != nil {
				t.Fatal(err)
			}
			if grant, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u1", "WELCOME"); err == nil || grant.ID != "" {
				t.Fatalf("grant=%+v err=%v want rollback", grant, err)
			}
			var status int16
			var userID *string
			var redeemedAt *time.Time
			if err := env.promoPool.QueryRow(ctx, `SELECT status,user_id,redeemed_at FROM promo_coupons WHERE id='coupon-1'`).Scan(&status, &userID, &redeemedAt); err != nil {
				t.Fatal(err)
			}
			if status != CouponStatusUnused || userID != nil || redeemedAt != nil {
				t.Fatalf("coupon changed: status=%d user=%v redeemed_at=%v", status, userID, redeemedAt)
			}
			if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants`); got != 0 {
				t.Fatalf("grants=%d want 0", got)
			}
			if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 0 {
				t.Fatalf("journals=%d want 0", got)
			}
		})
	}
}

func redeemCouponAfterAdvisoryLockWait(t *testing.T, env *testEnv, whileBlocked func()) (Grant, error, time.Time) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	lockTx, err := env.promoPool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin advisory lock transaction: %v", err)
	}
	defer lockTx.Rollback(ctx)

	var lockKey int64
	if err := lockTx.QueryRow(ctx, `
		SELECT hashtextextended($1 || chr(31) || $2 || chr(31) || $3, 23)`,
		"t1", "u1", "c1").Scan(&lockKey); err != nil {
		t.Fatalf("compute advisory lock key: %v", err)
	}
	if _, err := lockTx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, lockKey); err != nil {
		t.Fatalf("acquire advisory lock: %v", err)
	}

	type result struct {
		grant Grant
		err   error
	}
	results := make(chan result, 1)
	go func() {
		grant, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u1", "WELCOME")
		results <- result{grant: grant, err: err}
	}()

	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting int
		if err := env.promoPool.QueryRow(ctx, `
			SELECT count(*) FROM pg_locks waiter
			JOIN pg_stat_activity activity ON activity.pid=waiter.pid
			WHERE waiter.locktype='advisory'
				AND waiter.database=(SELECT oid FROM pg_database WHERE datname=current_database())
				AND waiter.classid=(($1::bigint >> 32) & 4294967295)::oid
				AND waiter.objid=($1::bigint & 4294967295)::oid
				AND NOT waiter.granted
				AND activity.wait_event_type='Lock'
				AND activity.wait_event='advisory'
				AND activity.query LIKE '%pg_advisory_xact_lock%'`, lockKey).Scan(&waiting); err != nil {
			t.Fatalf("poll advisory lock wait: %v", err)
		}
		if waiting > 0 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("redemption did not wait on advisory lock: %v", ctx.Err())
		case <-ticker.C:
		}
	}

	var releaseAt time.Time
	if err := env.promoPool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&releaseAt); err != nil {
		t.Fatalf("read pre-release database time: %v", err)
	}
	whileBlocked()
	if err := lockTx.Commit(ctx); err != nil {
		t.Fatalf("release advisory lock: %v", err)
	}
	select {
	case res := <-results:
		return res.grant, res.err, releaseAt
	case <-ctx.Done():
		t.Fatalf("redemption did not finish after advisory lock release: %v", ctx.Err())
		return Grant{}, nil, time.Time{}
	}
}
