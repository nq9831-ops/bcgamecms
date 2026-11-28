package promo

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"

	"bcgame/internal/ledger"
)

func TestEvaluateDepositFirstHitAndDuplicate(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 100, 20, 2)
	grants, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(grants) != 1 || grants[0].RewardMinor != 20 || grants[0].Status != GrantStatusIssued {
		t.Fatalf("grants=%+v", grants)
	}
	again, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 1 || again[0].ID != grants[0].ID || again[0].Status != GrantStatusIssued {
		t.Fatalf("duplicate=%+v", again)
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants`); got != 1 {
		t.Fatalf("grants=%d want 1", got)
	}
	if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 1 {
		t.Fatalf("journals=%d want 1", got)
	}
	walletID, err := env.ledger.CreateAccount(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, bonus, err := env.ledger.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatal(err)
	}
	if bonus != 20 {
		t.Fatalf("bonus_locked=%d want 20", bonus)
	}
}

func TestFirstDepositBelowThresholdDoesNotPoisonEligibility(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 100, 20, 1)
	first, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 50, "dep-low")
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 0 {
		t.Fatalf("first=%+v", first)
	}
	second, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-high")
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 0 {
		t.Fatalf("second must not be first deposit: %+v", second)
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_deposit_events WHERE user_id='u1'`); got != 2 {
		t.Fatalf("events=%d want 2", got)
	}
}

func TestEvaluateDepositPerUserLimit(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedReloadCampaign(t, env, 1, 10, 1)
	for _, id := range []string{"dep-1", "dep-2"} {
		grants, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, id)
		if err != nil {
			t.Fatal(err)
		}
		if id == "dep-1" && len(grants) != 1 {
			t.Fatalf("first=%+v", grants)
		}
		if id == "dep-2" && len(grants) != 0 {
			t.Fatalf("over limit=%+v", grants)
		}
	}
}

func TestEvaluateDepositConflictingReplayRejected(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedReloadCampaign(t, env, 10, 10, 1)
	if _, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-same"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 200, "dep-same"); !errors.Is(err, ErrDepositEventConflict) {
		t.Fatalf("changed amount err=%v want ErrDepositEventConflict", err)
	}
	if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 1 {
		t.Fatalf("journals=%d want 1", got)
	}
}

func TestEvaluateDepositConflictIncludesUserAndCurrency(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedReloadCampaign(t, env, 10, 10, 1)
	if _, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-conflict"); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, user, currency string
		amount               int64
	}{
		{"user", "u2", "CNY", 100},
		{"currency", "u1", "USD", 100},
		{"amount", "u1", "CNY", 101},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", tt.user, tt.currency, tt.amount, "dep-conflict"); !errors.Is(err, ErrDepositEventConflict) {
				t.Fatalf("err=%v want ErrDepositEventConflict", err)
			}
		})
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_deposit_events`); got != 1 {
		t.Fatalf("events=%d want 1", got)
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants`); got != 1 {
		t.Fatalf("grants=%d want 1", got)
	}
	if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 1 {
		t.Fatalf("journals=%d want 1", got)
	}
}

func TestEvaluateDepositTenantIsolation(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedReloadCampaign(t, env, 1, 10, 1)
	grants, err := env.store.EvaluateDeposit(ctx, env.ledger, "t2", "u1", "CNY", 100, "dep-t2")
	if err != nil {
		t.Fatal(err)
	}
	if len(grants) != 0 {
		t.Fatalf("cross-tenant grants=%+v", grants)
	}
	if _, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-t2"); err != nil {
		t.Fatalf("same order id must be independent across tenants: %v", err)
	}
}

func TestEvaluateDepositRejectsInvalidArguments(t *testing.T) {
	store := NewStore(nil)
	for _, tt := range []struct {
		name, tenant, user, currency, order string
		amount                              int64
	}{
		{"empty tenant", "", "u1", "CNY", "dep", 1},
		{"empty user", "t1", "", "CNY", "dep", 1},
		{"empty currency", "t1", "u1", "", "dep", 1},
		{"empty order", "t1", "u1", "CNY", "", 1},
		{"zero amount", "t1", "u1", "CNY", "dep", 0},
		{"negative amount", "t1", "u1", "CNY", "dep", -1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := store.EvaluateDeposit(context.Background(), nil, tt.tenant, tt.user, tt.currency, tt.amount, tt.order); !errors.Is(err, ErrInvalidArgument) {
				t.Fatalf("err=%v want ErrInvalidArgument", err)
			}
		})
	}
}

func TestEvaluateDepositConcurrentConflictingPayloads(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedReloadCampaign(t, env, 10, 10, 1)
	start := make(chan struct{})
	type result struct {
		grants []Grant
		err    error
	}
	results := make(chan result, 2)
	var wg sync.WaitGroup
	for _, userID := range []string{"u1", "u2"} {
		wg.Add(1)
		go func(userID string) {
			defer wg.Done()
			<-start
			grants, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", userID, "CNY", 100, "dep-race-conflict")
			results <- result{grants, err}
		}(userID)
	}
	close(start)
	wg.Wait()
	close(results)
	var successes, conflicts int
	for res := range results {
		if res.err == nil {
			successes++
			if len(res.grants) != 1 {
				t.Fatalf("grants=%+v", res.grants)
			}
		} else if errors.Is(res.err, ErrDepositEventConflict) {
			conflicts++
		} else {
			t.Fatalf("concurrent payload conflict returned %v", res.err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("successes=%d conflicts=%d", successes, conflicts)
	}
}

func TestEvaluateDepositDuplicateDoesNotEvaluateNewCampaigns(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedReloadCampaign(t, env, 1, 10, 1)
	first, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-fixed")
	if err != nil {
		t.Fatal(err)
	}
	seedFirstCampaign(t, env, 1, 20, 1)
	again, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-fixed")
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 1 || again[0].ID != first[0].ID || again[0].CampaignID != "reload-campaign" {
		t.Fatalf("duplicate evaluated a newly added campaign: first=%+v again=%+v", first, again)
	}
	next, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-next")
	if err != nil {
		t.Fatal(err)
	}
	if len(next) != 0 {
		t.Fatalf("later deposit must not receive first-deposit campaign: %+v", next)
	}
}

func TestEvaluateDepositReplayDoesNotIncludeNestedOrderIDGrants(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedReloadCampaign(t, env, 10, 10, 1)
	first, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep:nested"); err != nil {
		t.Fatal(err)
	}
	again, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep")
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 1 || again[0].ID != first[0].ID {
		t.Fatalf("replay included another event's grants: %+v", again)
	}
}

func TestEvaluateDepositAmountWindowAndUnboundedMaximum(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedReloadCampaign(t, env, 10, 10, 1)
	if _, err := env.promoPool.Exec(ctx, `UPDATE promo_campaigns SET rules=jsonb_set(rules, '{trigger}', '{"min_amount_minor":100,"max_amount_minor":200}') WHERE id='reload-campaign'`); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		order  string
		amount int64
		want   int
	}{
		{"dep-low", 99, 0},
		{"dep-min", 100, 1},
		{"dep-max", 200, 1},
		{"dep-high", 201, 0},
	} {
		grants, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", tt.amount, tt.order)
		if err != nil {
			t.Fatal(err)
		}
		if len(grants) != tt.want {
			t.Fatalf("%s grants=%+v want %d", tt.order, grants, tt.want)
		}
	}
	if _, err := env.promoPool.Exec(ctx, `UPDATE promo_campaigns SET rules=jsonb_set(rules, '{trigger}', '{"min_amount_minor":1,"max_amount_minor":0}') WHERE id='reload-campaign'`); err != nil {
		t.Fatal(err)
	}
	grants, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", math.MaxInt64, "dep-unbounded")
	if err != nil {
		t.Fatal(err)
	}
	if len(grants) != 1 || grants[0].RewardMinor != 10 {
		t.Fatalf("unbounded grants=%+v", grants)
	}
}

func TestEvaluateDepositSkipsInactiveWrongTypeAndOutOfWindowCampaigns(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int16
		typeID int16
		start  string
		end    string
	}{
		{"draft", 1, 2, "-1 hour", "1 day"},
		{"pending approval", 2, 2, "-1 hour", "1 day"},
		{"paused", 4, 2, "-1 hour", "1 day"},
		{"ended", 5, 2, "-1 hour", "1 day"},
		{"rejected", 6, 2, "-1 hour", "1 day"},
		{"coupon", 3, 3, "-1 hour", "1 day"},
		{"future", 3, 2, "1 hour", "2 hours"},
		{"expired", 3, 2, "-2 hours", "-1 hour"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := setupPromo(t)
			seedReloadCampaign(t, env, 1, 10, 1)
			if _, err := env.promoPool.Exec(context.Background(), `
				UPDATE promo_campaigns SET status=$1, type=$2,
					start_at=now()+$3::interval, end_at=now()+$4::interval
				WHERE id='reload-campaign'`, tt.status, tt.typeID, tt.start, tt.end); err != nil {
				t.Fatal(err)
			}
			grants, err := env.store.EvaluateDeposit(context.Background(), env.ledger, "t1", "u1", "CNY", 100, "dep-skip")
			if err != nil {
				t.Fatal(err)
			}
			if len(grants) != 0 {
				t.Fatalf("grants=%+v want none", grants)
			}
		})
	}
}

func TestEvaluateDepositInvalidActiveRulesAreErrors(t *testing.T) {
	for _, tt := range []struct {
		name   string
		rules  string
		amount int64
	}{
		{"invalid rule object", `{"reward":{"calc":"unknown"},"constraint":{"expire_seconds":60}}`, 100},
		{"percent rounds to zero", `{"trigger":{"min_amount_minor":1},"reward":{"calc":"percent","percent_bp":1,"max_reward_minor":100},"constraint":{"turnover_multiple":1,"expire_seconds":60}}`, 1},
		{"reward overflow", `{"trigger":{"min_amount_minor":1},"reward":{"calc":"percent","percent_bp":10000,"max_reward_minor":9223372036854775807},"constraint":{"turnover_multiple":1,"expire_seconds":60}}`, math.MaxInt64},
		{"wagering overflow", `{"trigger":{"min_amount_minor":1},"reward":{"calc":"fixed","fixed_minor":9223372036854775807,"max_reward_minor":9223372036854775807},"constraint":{"turnover_multiple":2,"expire_seconds":60}}`, 1},
		{"expiry duration overflow", `{"trigger":{"min_amount_minor":1},"reward":{"calc":"fixed","fixed_minor":10,"max_reward_minor":10},"constraint":{"turnover_multiple":1,"expire_seconds":9223372036854775807}}`, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := setupPromo(t)
			seedReloadCampaign(t, env, 1, 10, 1)
			if _, err := env.promoPool.Exec(context.Background(), `UPDATE promo_campaigns SET rules=$1::jsonb WHERE id='reload-campaign'`, tt.rules); err != nil {
				t.Fatal(err)
			}
			grants, err := env.store.EvaluateDeposit(context.Background(), env.ledger, "t1", "u1", "CNY", tt.amount, "dep-invalid")
			if err == nil || !strings.Contains(err.Error(), "promo:") {
				t.Fatalf("grants=%+v err=%v want promo error", grants, err)
			}
			if len(grants) != 0 {
				t.Fatalf("invalid rules produced grants: %+v", grants)
			}
			if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants`); got != 0 {
				t.Fatalf("grants persisted=%d want 0", got)
			}
			if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_deposit_events`); got != 0 {
				t.Fatalf("events persisted=%d want 0 after rolled-back evaluation", got)
			}
			if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 0 {
				t.Fatalf("journals persisted=%d want 0", got)
			}
		})
	}
}

func TestEvaluateDepositLedgerDownThenRetry(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 100, 20, 1)
	grants, err := env.store.EvaluateDeposit(ctx, brokenLedger(t), "t1", "u1", "CNY", 100, "dep-down")
	if !errors.Is(err, ErrLedgerUnavailable) || len(grants) != 0 {
		t.Fatalf("outage grants=%+v err=%v want ErrLedgerUnavailable", grants, err)
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants WHERE status=1`); got != 1 {
		t.Fatalf("pending grants=%d want 1", got)
	}
	grants, err = env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-down")
	if err != nil {
		t.Fatal(err)
	}
	if len(grants) != 1 || grants[0].Status != GrantStatusIssued {
		t.Fatalf("retry=%+v", grants)
	}
	if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 1 {
		t.Fatalf("journals=%d want 1", got)
	}
}

func TestEvaluateDepositPendingResumesAfterCampaignEnds(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 100, 20, 1)
	if _, err := env.store.EvaluateDeposit(ctx, brokenLedger(t), "t1", "u1", "CNY", 100, "dep-ended"); !errors.Is(err, ErrLedgerUnavailable) {
		t.Fatalf("outage err=%v", err)
	}
	if _, err := env.promoPool.Exec(ctx, `
		UPDATE promo_campaigns SET status=5,
			start_at=(SELECT created_at FROM promo_deposit_events WHERE deposit_order_id='dep-ended')-interval '2 hours',
			end_at=(SELECT created_at FROM promo_deposit_events WHERE deposit_order_id='dep-ended')-interval '1 hour'
		WHERE id='first-campaign'`); err != nil {
		t.Fatal(err)
	}
	grants, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-ended")
	if err != nil {
		t.Fatal(err)
	}
	if len(grants) != 1 || grants[0].Status != GrantStatusIssued {
		t.Fatalf("pending grant did not resume independently of campaign state: %+v", grants)
	}
}

func TestEvaluateDepositLimitCountsPendingGrant(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedReloadCampaign(t, env, 1, 10, 1)
	if _, err := env.store.EvaluateDeposit(ctx, brokenLedger(t), "t1", "u1", "CNY", 100, "dep-pending"); !errors.Is(err, ErrLedgerUnavailable) {
		t.Fatalf("outage err=%v", err)
	}
	grants, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-next")
	if err != nil {
		t.Fatal(err)
	}
	if len(grants) != 0 {
		t.Fatalf("pending grant must consume per-user limit: %+v", grants)
	}
}

func TestEvaluateDepositGrantAndJournalSnapshots(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 100, 20, 2)
	grants, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-snapshot")
	if err != nil {
		t.Fatal(err)
	}
	grant := grants[0]
	if _, err := ulid.ParseStrict(grant.ID); err != nil {
		t.Fatalf("grant id is not ULID: %q: %v", grant.ID, err)
	}
	if grant.TenantID != "t1" || grant.UserID != "u1" || grant.CampaignID != "first-campaign" || grant.CouponID != nil || grant.Currency != "CNY" || grant.RewardMinor != 20 || grant.Status != GrantStatusIssued {
		t.Fatalf("grant=%+v", grant)
	}
	if grant.IdempotencyKey != "promo:dep-snapshot:first-campaign" || grant.JournalNo != "promo-grant:"+grant.ID {
		t.Fatalf("keys=%+v", grant)
	}
	if grant.IssuedAt == nil || grant.ExpireAt.IsZero() {
		t.Fatalf("timestamps=%+v", grant)
	}
	if grant.ExpireAt.Location() != time.UTC || grant.IssuedAt.Location() != time.UTC {
		t.Fatalf("grant timestamps must use UTC: expire=%s issued=%s", grant.ExpireAt.Location(), grant.IssuedAt.Location())
	}
	var eventTime time.Time
	if err := env.promoPool.QueryRow(ctx, `SELECT created_at FROM promo_deposit_events WHERE deposit_order_id='dep-snapshot'`).Scan(&eventTime); err != nil {
		t.Fatal(err)
	}
	if !grant.ExpireAt.Equal(eventTime.Add(time.Hour)) {
		t.Fatalf("expire_at=%s want event snapshot %s", grant.ExpireAt, eventTime.Add(time.Hour))
	}
	var required int64
	var wageringStatus int16
	if err := env.promoPool.QueryRow(ctx, `SELECT required_minor,status FROM promo_wagering WHERE grant_id=$1`, grant.ID).Scan(&required, &wageringStatus); err != nil {
		t.Fatal(err)
	}
	if required != 40 || wageringStatus != 1 {
		t.Fatalf("required=%d status=%d want 40,1", required, wageringStatus)
	}
	var bizType, bizRef, currency, operatorID string
	var operatorType int16
	var amount int64
	if err := env.ledgerPool.QueryRow(ctx, `SELECT biz_type,biz_ref,currency,operator_type,operator_id,amount_minor FROM ledger_journals WHERE journal_no=$1`, grant.JournalNo).Scan(&bizType, &bizRef, &currency, &operatorType, &operatorID, &amount); err != nil {
		t.Fatal(err)
	}
	if bizType != "bonus" || bizRef != grant.ID || currency != "CNY" || operatorType != 1 || operatorID != "promo" || amount != 20 {
		t.Fatalf("journal=(%s,%s,%s,%d,%s,%d)", bizType, bizRef, currency, operatorType, operatorID, amount)
	}
	var walletDirection string
	var walletBucket, walletAmount int64
	sawExpense, sawWallet := false, false
	rows, err := env.ledgerPool.Query(ctx, `
		SELECT a.owner_type,a.subject,p.bucket,p.direction,p.amount_minor
		FROM ledger_postings p JOIN ledger_accounts a ON a.id=p.account_id
		WHERE p.journal_id=(SELECT id FROM ledger_journals WHERE journal_no=$1)
		ORDER BY CASE a.owner_type WHEN 2 THEN 0 ELSE 1 END`, grant.JournalNo)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var postings int
	for rows.Next() {
		var owner int16
		var subject, direction string
		var bucket, value int64
		if err := rows.Scan(&owner, &subject, &bucket, &direction, &value); err != nil {
			t.Fatal(err)
		}
		postings++
		if owner == 2 {
			sawExpense = true
			if subject != "PLATFORM_PROMO_EXPENSE" || bucket != 1 || direction != "D" || value != 20 {
				t.Fatalf("expense posting=(%s,%d,%s,%d)", subject, bucket, direction, value)
			}
		} else {
			sawWallet = true
			walletDirection, walletBucket, walletAmount = direction, bucket, value
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if postings != 2 || !sawExpense || !sawWallet || walletDirection != "C" || walletBucket != 4 || walletAmount != 20 {
		t.Fatalf("postings=%d wallet=(%s,%d,%d)", postings, walletDirection, walletBucket, walletAmount)
	}
}

func TestEvaluateDepositZeroTurnoverReleasesImmediately(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 1, 20, 0)
	grants, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 1, "dep-zero-turnover")
	if err != nil {
		t.Fatal(err)
	}
	if len(grants) != 1 || grants[0].Status != GrantStatusIssued {
		t.Fatalf("grants=%+v want one issued grant", grants)
	}
	grant := grants[0]
	walletID, err := env.ledger.CreateAccount(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	available, _, _, bonus, err := env.ledger.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatal(err)
	}
	if available != 20 || bonus != 0 {
		t.Fatalf("available/bonus=%d/%d want 20/0", available, bonus)
	}
	assertWagering(t, env, grant.ID, 0, 0, WageringStatusCompleted)
	metadata := loadReleaseMetadata(t, env, grant.ID)
	if metadata.JournalNo != releaseJournalNo(grant.ID) || metadata.ReleasedAt == nil {
		t.Fatalf("release metadata=%+v", metadata)
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants`); got != 1 {
		t.Fatalf("grants=%d want 1", got)
	}
	assertReleaseJournalCount(t, env, 1)
	assertReleasePosting(t, env, grant.ID, 20)
	if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 2 {
		t.Fatalf("journals=%d want one grant and one release journal", got)
	}
}

func TestEvaluateDepositConcurrentDuplicateCreatesOneGrant(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedReloadCampaign(t, env, 10, 10, 1)
	const callers = 8
	start := make(chan struct{})
	type result struct {
		grants []Grant
		err    error
	}
	results := make(chan result, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			grants, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-concurrent")
			results <- result{grants, err}
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	var id string
	for res := range results {
		if res.err != nil {
			t.Fatal(res.err)
		}
		if len(res.grants) != 1 || res.grants[0].Status != GrantStatusIssued {
			t.Fatalf("grants=%+v", res.grants)
		}
		if id == "" {
			id = res.grants[0].ID
		} else if res.grants[0].ID != id {
			t.Fatalf("grant ids=%s,%s", id, res.grants[0].ID)
		}
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants`); got != 1 {
		t.Fatalf("grants=%d want 1", got)
	}
	if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 1 {
		t.Fatalf("journals=%d want 1", got)
	}
}

func TestEvaluateDepositConcurrentEventsRespectPerUserLimit(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedReloadCampaign(t, env, 1, 10, 1)
	const callers = 8
	start := make(chan struct{})
	errs := make(chan error, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, fmt.Sprintf("dep-limit-%d", i))
			errs <- err
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants`); got != 1 {
		t.Fatalf("grants=%d want 1", got)
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_deposit_events`); got != callers {
		t.Fatalf("events=%d want %d", got, callers)
	}
}

func TestEvaluateDepositPartialMultiCampaignFailureAndRecovery(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 1, 10, 1)
	seedReloadCampaign(t, env, 1, 20, 2)
	rejectGrantIssueForCampaign(t, env, "reload-campaign")

	grants, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-partial")
	if err == nil {
		t.Fatal("second campaign failure must be returned")
	}
	if len(grants) != 1 || grants[0].CampaignID != "first-campaign" || grants[0].Status != GrantStatusIssued {
		t.Fatalf("successful grants=%+v", grants)
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants WHERE status=1`); got != 1 {
		t.Fatalf("pending=%d want 1", got)
	}
	if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 2 {
		t.Fatalf("journals=%d want both committed journals despite local update failure", got)
	}
	firstID := grants[0].ID
	firstJournal := grants[0].JournalNo

	again, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-partial")
	if err == nil || len(again) != 1 || again[0].ID != firstID || again[0].Status != GrantStatusIssued {
		t.Fatalf("retry=%+v err=%v", again, err)
	}
	if got := countRowsArgs(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals WHERE journal_no=$1`, firstJournal); got != 1 {
		t.Fatalf("first journal rows=%d want 1", got)
	}
	if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 2 {
		t.Fatalf("retry duplicated journal: %d", got)
	}

	dropRejectedGrantIssue(t, env)
	recovered, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-partial")
	if err != nil {
		t.Fatal(err)
	}
	if len(recovered) != 2 {
		t.Fatalf("recovered=%+v want both grants", recovered)
	}
	for _, grant := range recovered {
		if grant.Status != GrantStatusIssued {
			t.Fatalf("recovered grant=%+v", grant)
		}
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants`); got != 2 {
		t.Fatalf("grants=%d want 2", got)
	}
	if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 2 {
		t.Fatalf("journals=%d want 2", got)
	}
	if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_postings`); got != 4 {
		t.Fatalf("postings=%d want 4", got)
	}
	if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM (SELECT journal_no FROM ledger_journals GROUP BY journal_no HAVING count(*)<>1) duplicates`); got != 0 {
		t.Fatalf("duplicate journals=%d", got)
	}
}

func TestEvaluateDepositContinuesAndJoinsGrantErrors(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 1, 10, 1)
	seedReloadCampaign(t, env, 1, 20, 1)
	rejectGrantIssueForCampaign(t, env, "")
	grants, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-two-errors")
	if err == nil || len(grants) != 0 {
		t.Fatalf("grants=%+v err=%v", grants, err)
	}
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok || len(joined.Unwrap()) != 2 {
		t.Fatalf("error must join two independent grant failures: %v", err)
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants WHERE status=1`); got != 2 {
		t.Fatalf("pending=%d want 2", got)
	}
	if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 2 {
		t.Fatalf("journals=%d want 2", got)
	}
}

func TestIssueGrantConcurrentAttemptsPostOnce(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 1, 20, 1)
	if _, err := env.store.EvaluateDeposit(ctx, brokenLedger(t), "t1", "u1", "CNY", 100, "dep-issue-race"); !errors.Is(err, ErrLedgerUnavailable) {
		t.Fatalf("outage err=%v", err)
	}
	grant := loadGrant(t, env, "promo:dep-issue-race:first-campaign")
	const callers = 6
	start := make(chan struct{})
	type result struct {
		grant Grant
		err   error
	}
	results := make(chan result, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			got, err := env.store.issueGrant(ctx, env.ledger, grant)
			results <- result{got, err}
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	for res := range results {
		if res.err != nil {
			t.Fatal(res.err)
		}
		if res.grant.ID != grant.ID || res.grant.Status != GrantStatusIssued || res.grant.IssuedAt == nil {
			t.Fatalf("issued=%+v", res.grant)
		}
	}
	if got := countRowsArgs(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals WHERE journal_no=$1`, grant.JournalNo); got != 1 {
		t.Fatalf("journals=%d want 1", got)
	}
}

func TestIssueGrantReconcilesExistingJournal(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 1, 20, 1)
	if _, err := env.store.EvaluateDeposit(ctx, brokenLedger(t), "t1", "u1", "CNY", 100, "dep-existing-journal"); !errors.Is(err, ErrLedgerUnavailable) {
		t.Fatalf("outage err=%v", err)
	}
	grant := loadGrant(t, env, "promo:dep-existing-journal:first-campaign")
	walletID, err := env.ledger.CreateAccount(ctx, grant.TenantID, grant.UserID, grant.Currency)
	if err != nil {
		t.Fatal(err)
	}
	expenseID, err := env.ledger.EnsurePlatformAccount(ctx, grant.TenantID, "PLATFORM_PROMO_EXPENSE", grant.Currency)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.ledger.Post(ctx, ledger.PostParams{
		TenantID: grant.TenantID, JournalNo: grant.JournalNo, BizType: "bonus", BizRef: grant.ID,
		Currency: grant.Currency, OperatorType: 1, OperatorID: "promo",
		Entries: []ledger.Entry{{AccountID: expenseID, Bucket: 1, Direction: "D", Amount: grant.RewardMinor}, {AccountID: walletID, Bucket: 4, Direction: "C", Amount: grant.RewardMinor}},
	}); err != nil {
		t.Fatal(err)
	}
	issued, err := env.store.issueGrant(ctx, env.ledger, grant)
	if err != nil {
		t.Fatal(err)
	}
	if issued.Status != GrantStatusIssued || issued.IssuedAt == nil {
		t.Fatalf("issued=%+v", issued)
	}
	if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 1 {
		t.Fatalf("journals=%d want 1", got)
	}
	_, _, _, bonus, err := env.ledger.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatal(err)
	}
	if bonus != 20 {
		t.Fatalf("bonus=%d want 20", bonus)
	}
}

func TestIssueGrantDoesNotReissueReclaimedGrant(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 1, 20, 1)
	if _, err := env.store.EvaluateDeposit(ctx, brokenLedger(t), "t1", "u1", "CNY", 100, "dep-reclaimed"); !errors.Is(err, ErrLedgerUnavailable) {
		t.Fatalf("outage err=%v", err)
	}
	grant := loadGrant(t, env, "promo:dep-reclaimed:first-campaign")
	if _, err := env.promoPool.Exec(ctx, `UPDATE promo_grants SET status=3 WHERE id=$1`, grant.ID); err != nil {
		t.Fatal(err)
	}
	got, err := env.store.issueGrant(ctx, env.ledger, grant)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != GrantStatusReclaimed {
		t.Fatalf("grant=%+v want reclaimed", got)
	}
	if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 0 {
		t.Fatalf("journals=%d want 0", got)
	}
}

func rejectGrantIssueForCampaign(t *testing.T, env *testEnv, campaignID string) {
	t.Helper()
	condition := `TRUE`
	if campaignID != "" {
		quoted := strings.ReplaceAll(campaignID, "'", "''")
		condition = fmt.Sprintf(`NEW.id IN (SELECT id FROM promo_grants WHERE campaign_id='%s')`, quoted)
	}
	_, err := env.promoPool.Exec(context.Background(), fmt.Sprintf(`
		CREATE OR REPLACE FUNCTION promo.reject_test_grant_issue() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF OLD.status=1 AND NEW.status=2 AND (%s) THEN
				RAISE EXCEPTION 'test rejected grant status update';
			END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER reject_test_grant_issue BEFORE UPDATE OF status ON promo_grants
		FOR EACH ROW EXECUTE FUNCTION promo.reject_test_grant_issue();`, condition))
	if err != nil {
		t.Fatalf("install grant failure trigger: %v", err)
	}
	t.Cleanup(func() { dropRejectedGrantIssue(t, env) })
}

func dropRejectedGrantIssue(t *testing.T, env *testEnv) {
	t.Helper()
	if _, err := env.promoPool.Exec(context.Background(), `
		DROP TRIGGER IF EXISTS reject_test_grant_issue ON promo_grants;
		DROP FUNCTION IF EXISTS promo.reject_test_grant_issue();`); err != nil {
		t.Fatalf("drop grant failure trigger: %v", err)
	}
}

func countRowsArgs(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&count); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	return count
}

func loadGrant(t *testing.T, env *testEnv, idempotencyKey string) Grant {

	t.Helper()
	var grant Grant
	if err := env.promoPool.QueryRow(context.Background(), `
		SELECT id,tenant_id,user_id,campaign_id,coupon_id,reward_minor,currency,status,
			idempotency_key,journal_no,expire_at,issued_at
		FROM promo_grants WHERE tenant_id='t1' AND idempotency_key=$1`, idempotencyKey).
		Scan(&grant.ID, &grant.TenantID, &grant.UserID, &grant.CampaignID, &grant.CouponID,
			&grant.RewardMinor, &grant.Currency, &grant.Status, &grant.IdempotencyKey,
			&grant.JournalNo, &grant.ExpireAt, &grant.IssuedAt); err != nil {
		t.Fatalf("load grant: %v", err)
	}
	return grant
}
