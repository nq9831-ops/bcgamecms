package risk

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestEvaluateAmountLimitUsesStrictThreshold(t *testing.T) {
	store, pool := setupRuleStore(t)
	ruleID := addRule(t, pool, ruleParams{
		TenantID: "tenant-1", Code: "amount", RuleType: "amount_limit", Scene: "withdraw",
		ThresholdMinor: pointer(int64(1000)), Action: Deny, Score: 25, Enabled: true,
	})
	req := validRequest()

	atThreshold, err := store.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatalf("evaluate at threshold: %v", err)
	}
	if atThreshold.Action != Allow || atThreshold.Score != 0 || len(atThreshold.RuleIDs) != 0 {
		t.Fatalf("decision at threshold = %+v, want allow with no matches", atThreshold)
	}

	req.AmountMinor = 1001
	aboveThreshold, err := store.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatalf("evaluate above threshold: %v", err)
	}
	if aboveThreshold.Action != Deny || aboveThreshold.Score != 25 || !slices.Equal(aboveThreshold.RuleIDs, []int64{ruleID}) {
		t.Fatalf("decision above threshold = %+v, want deny score=25 rules=[%d]", aboveThreshold, ruleID)
	}
}

func TestEvaluateIgnoresDisabledAndOutOfScopeRules(t *testing.T) {
	store, pool := setupRuleStore(t)
	base := ruleParams{
		TenantID: "tenant-1", Code: "amount", RuleType: "amount_limit", Scene: "withdraw",
		ThresholdMinor: pointer(int64(1)), Action: Deny, Score: 50, Enabled: true,
	}
	disabled := base
	disabled.Code = "disabled"
	disabled.Enabled = false
	addRule(t, pool, disabled)
	otherTenant := base
	otherTenant.Code = "other-tenant"
	otherTenant.TenantID = "tenant-2"
	addRule(t, pool, otherTenant)
	otherScene := base
	otherScene.Code = "other-scene"
	otherScene.Scene = "bet"
	addRule(t, pool, otherScene)

	decision, err := store.Evaluate(context.Background(), validRequest())
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	if decision.Action != Allow || decision.Score != 0 || len(decision.RuleIDs) != 0 {
		t.Fatalf("decision = %+v, want allow with no matches", decision)
	}
}

func TestEvaluateVelocityUsesLeftOpenSlidingWindowAndRequestScope(t *testing.T) {
	store, pool := setupRuleStore(t)
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	store = NewStore(pool, WithClock(newFakeClock(now)))
	ruleID := addRule(t, pool, ruleParams{
		TenantID: "tenant-1", Code: "velocity", RuleType: "velocity", Scene: "withdraw", SubjectType: "user",
		ThresholdCount: pointer(int64(2)), WindowSeconds: pointer(int64(60)), Action: Review, Score: 20, Enabled: true,
	})
	req := validRequest()
	seedEvent(t, pool, req, now.Add(-61*time.Second))
	seedEvent(t, pool, req, now.Add(-60*time.Second))
	seedEvent(t, pool, req, now.Add(-59*time.Second))

	beforeLimit, err := store.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatalf("evaluate before limit: %v", err)
	}
	if beforeLimit.Action != Allow || beforeLimit.Score != 0 {
		t.Fatalf("decision before limit = %+v, want allow", beforeLimit)
	}

	for _, mutate := range []func(*Request){
		func(r *Request) { r.TenantID = "tenant-2" },
		func(r *Request) { r.UserID = "user-2" },
		func(r *Request) { r.Scene = "bet" },
		func(r *Request) { r.Currency = "USD" },
	} {
		other := req
		mutate(&other)
		seedEvent(t, pool, other, now.Add(-time.Second))
	}

	seedEvent(t, pool, req, now.Add(time.Second))
	stillBeforeLimit, err := store.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatalf("evaluate with out-of-scope events: %v", err)
	}
	if stillBeforeLimit.Action != Allow {
		t.Fatalf("decision with out-of-scope events = %+v, want allow", stillBeforeLimit)
	}

	seedEvent(t, pool, req, now)
	atLimit, err := store.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatalf("evaluate at limit: %v", err)
	}
	if atLimit.Action != Review || atLimit.Score != 20 || !slices.Equal(atLimit.RuleIDs, []int64{ruleID}) {
		t.Fatalf("decision at limit = %+v, want review score=20 rules=[%d]", atLimit, ruleID)
	}
}

func TestEvaluateBlacklistMatchesOnlyConfiguredSubject(t *testing.T) {
	for _, subject := range []string{"user", "ip", "device"} {
		t.Run(subject, func(t *testing.T) {
			store, pool := setupRuleStore(t)
			req := validRequest()
			value := req.UserID
			switch subject {
			case "ip":
				value = req.IP
			case "device":
				value = req.DeviceID
			}
			ruleID := addRule(t, pool, ruleParams{
				TenantID: req.TenantID, Code: "blacklist", RuleType: "blacklist", Scene: req.Scene,
				SubjectType: subject, MatchValue: value, Action: Deny, Score: 40, Enabled: true,
			})

			matched, err := store.Evaluate(context.Background(), req)
			if err != nil {
				t.Fatalf("evaluate matching subject: %v", err)
			}
			if matched.Action != Deny || matched.Score != 40 || !slices.Equal(matched.RuleIDs, []int64{ruleID}) {
				t.Fatalf("matched decision = %+v, want deny score=40 rules=[%d]", matched, ruleID)
			}

			switch subject {
			case "user":
				req.UserID = "user-2"
			case "ip":
				req.IP = "203.0.113.11"
			case "device":
				req.DeviceID = "device-2"
			}
			unmatched, err := store.Evaluate(context.Background(), req)
			if err != nil {
				t.Fatalf("evaluate non-matching subject: %v", err)
			}
			if unmatched.Action != Allow || unmatched.Score != 0 || len(unmatched.RuleIDs) != 0 {
				t.Fatalf("unmatched decision = %+v, want allow", unmatched)
			}
		})
	}
}

func TestEvaluateBlacklistDoesNotMatchMissingIdentifier(t *testing.T) {
	store, pool := setupRuleStore(t)
	addRule(t, pool, ruleParams{
		TenantID: "tenant-1", Code: "device-blacklist", RuleType: "blacklist", Scene: "withdraw",
		SubjectType: "device", MatchValue: "device-1", Action: Deny, Score: 40, Enabled: true,
	})
	req := validRequest()
	req.DeviceID = ""
	decision, err := store.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatalf("evaluate missing device: %v", err)
	}
	if decision.Action != Allow {
		t.Fatalf("decision = %+v, want allow", decision)
	}
}

func TestEvaluateSceneSwitchBlocksOnlyItsSceneWhileEnabled(t *testing.T) {
	store, pool := setupRuleStore(t)
	ruleID := addRule(t, pool, ruleParams{
		TenantID: "tenant-1", Code: "withdraw-closed", RuleType: "scene_switch", Scene: "withdraw",
		MatchValue: "closed", Action: Deny, Score: 60, Enabled: true,
	})
	req := validRequest()
	decision, err := store.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatalf("evaluate closed scene: %v", err)
	}
	if decision.Action != Deny || decision.Score != 60 || !slices.Equal(decision.RuleIDs, []int64{ruleID}) {
		t.Fatalf("closed scene decision = %+v, want deny score=60 rules=[%d]", decision, ruleID)
	}

	req.Scene = "bet"
	otherScene, err := store.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatalf("evaluate other scene: %v", err)
	}
	if otherScene.Action != Allow {
		t.Fatalf("other scene decision = %+v, want allow", otherScene)
	}

	if _, err := pool.Exec(context.Background(), "UPDATE risk_rules SET enabled = false WHERE id = $1", ruleID); err != nil {
		t.Fatalf("disable scene switch: %v", err)
	}
	req.Scene = "withdraw"
	reopened, err := store.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatalf("evaluate reopened scene: %v", err)
	}
	if reopened.Action != Allow || reopened.Score != 0 {
		t.Fatalf("reopened scene decision = %+v, want allow", reopened)
	}
}

func TestEvaluateUsesMostSevereActionAndCapsScore(t *testing.T) {
	store, pool := setupRuleStore(t)
	amountID := addRule(t, pool, ruleParams{
		TenantID: "tenant-1", Code: "amount", RuleType: "amount_limit", Scene: "withdraw",
		ThresholdMinor: pointer(int64(500)), Action: Review, Score: 80, Enabled: true,
	})
	blacklistID := addRule(t, pool, ruleParams{
		TenantID: "tenant-1", Code: "blacklist", RuleType: "blacklist", Scene: "withdraw",
		SubjectType: "user", MatchValue: "user-1", Action: Deny, Score: 50, Enabled: true,
	})
	sceneID := addRule(t, pool, ruleParams{
		TenantID: "tenant-1", Code: "closed", RuleType: "scene_switch", Scene: "withdraw",
		MatchValue: "closed", Action: Review, Score: 30, Enabled: true,
	})

	decision, err := store.Evaluate(context.Background(), validRequest())
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	wantRules := []int64{amountID, blacklistID, sceneID}
	if decision.Action != Deny || decision.Score != 100 || !slices.Equal(decision.RuleIDs, wantRules) {
		t.Fatalf("decision = %+v, want deny score=100 rules=%v", decision, wantRules)
	}
}

func TestEvaluatePersistsRequestSnapshotAndResult(t *testing.T) {
	store, pool := setupRuleStore(t)
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	store = NewStore(pool, WithClock(newFakeClock(now)))
	ruleID := addRule(t, pool, ruleParams{
		TenantID: "tenant-1", Code: "amount", RuleType: "amount_limit", Scene: "withdraw",
		ThresholdMinor: pointer(int64(500)), Action: Review, Score: 35, Enabled: true,
	})
	req := validRequest()
	want, err := store.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}

	var got Request
	var action Action
	var score int
	var ruleIDs []int64
	var evaluatedAt time.Time
	if err := pool.QueryRow(context.Background(), `
		SELECT tenant_id, user_id, ip, device_id, scene, amount_minor, currency,
		       action, score, matched_rule_ids, evaluated_at
		FROM risk_decisions`).Scan(
		&got.TenantID, &got.UserID, &got.IP, &got.DeviceID, &got.Scene, &got.AmountMinor, &got.Currency,
		&action, &score, &ruleIDs, &evaluatedAt,
	); err != nil {
		t.Fatalf("read decision: %v", err)
	}
	if got != req || action != want.Action || score != want.Score || !slices.Equal(ruleIDs, want.RuleIDs) {
		t.Fatalf("stored decision request=%+v action=%d score=%d rules=%v, want %+v", got, action, score, ruleIDs, want)
	}
	if !slices.Equal(ruleIDs, []int64{ruleID}) {
		t.Fatalf("stored rules = %v, want [%d]", ruleIDs, ruleID)
	}
	if !evaluatedAt.Equal(now) {
		t.Fatalf("evaluated_at = %v, want %v", evaluatedAt, now)
	}
}

func TestEvaluateDoesNotRecordRequestAsEvent(t *testing.T) {
	store, pool := setupRuleStore(t)
	req := validRequest()
	seedEvent(t, pool, req, time.Date(2026, 11, 28, 11, 0, 0, 0, time.UTC))
	if _, err := store.Evaluate(context.Background(), req); err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	var count int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM risk_events").Scan(&count); err != nil {
		t.Fatalf("count events: %v", err)
	}
	if count != 1 {
		t.Fatalf("event count = %d, want 1", count)
	}
}

func TestEvaluateRejectsInvalidRequestWithoutDecision(t *testing.T) {
	store, pool := setupRuleStore(t)
	req := validRequest()
	req.Scene = "login"
	if _, err := store.Evaluate(context.Background(), req); err == nil {
		t.Fatal("Evaluate succeeded, want validation error")
	}
	if count := countDecisions(t, pool); count != 0 {
		t.Fatalf("decision count = %d, want 0", count)
	}
}

func TestEvaluateReturnsErrorForCanceledContext(t *testing.T) {
	store, pool := setupRuleStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.Evaluate(ctx, validRequest()); err == nil {
		t.Fatal("Evaluate succeeded with canceled context")
	}
	if count := countDecisions(t, pool); count != 0 {
		t.Fatalf("decision count = %d, want 0", count)
	}
}
