package risk

import (
	"context"
	"errors"
	"testing"
)

func TestRuleCRUDIsTenantScoped(t *testing.T) {
	store, pool := setupRisk(t)
	ctx := context.Background()
	input := RuleInput{
		Code: "large-deposit", RuleType: "amount_limit", Scene: "deposit",
		ThresholdMinor: pointer(int64(10000)), Action: Review, Score: 20, Enabled: true,
	}
	created, err := store.CreateRule(ctx, "t1", input)
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	if created.ID == 0 || created.TenantID != "t1" || created.Code != input.Code || !created.Enabled {
		t.Fatalf("created rule = %+v", created)
	}
	if _, err := store.CreateRule(ctx, "t1", input); err == nil {
		t.Fatal("duplicate tenant/code accepted")
	}
	other, err := store.CreateRule(ctx, "t2", input)
	if err != nil || other.ID == created.ID {
		t.Fatalf("same code in another tenant = %+v, %v", other, err)
	}

	rules, err := store.ListRules(ctx, "t1", "deposit")
	if err != nil || len(rules) != 1 || rules[0].ID != created.ID {
		t.Fatalf("ListRules = %+v, %v", rules, err)
	}
	all, err := store.ListRules(ctx, "t1", "")
	if err != nil || len(all) != 1 {
		t.Fatalf("unfiltered ListRules = %+v, %v", all, err)
	}
	if err := store.SetRuleEnabled(ctx, "t2", created.ID, false); err == nil {
		t.Fatal("cross-tenant enable update succeeded")
	}
	if err := store.SetRuleEnabled(ctx, "t1", created.ID, false); err != nil {
		t.Fatalf("SetRuleEnabled: %v", err)
	}
	disabled, err := store.ListRules(ctx, "t1", "deposit")
	if err != nil || len(disabled) != 1 || disabled[0].Enabled {
		t.Fatalf("disabled rule = %+v, %v", disabled, err)
	}

	updatedInput := input
	updatedInput.ThresholdMinor = pointer(int64(20000))
	updatedInput.Action = Deny
	updatedInput.Score = 80
	updatedInput.Enabled = false
	updated, err := store.UpdateRule(ctx, "t1", created.ID, updatedInput)
	if err != nil || updated.ThresholdMinor == nil || *updated.ThresholdMinor != 20000 || updated.Action != Deny || updated.Score != 80 || updated.Enabled {
		t.Fatalf("UpdateRule = %+v, %v", updated, err)
	}
	if _, err := store.UpdateRule(ctx, "t2", created.ID, updatedInput); err == nil {
		t.Fatal("cross-tenant rule update succeeded")
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM risk_rules WHERE id=$1`, created.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("rule count = %d, %v", count, err)
	}
}

func TestCreateRuleValidatesRuleShape(t *testing.T) {
	store, _ := setupRisk(t)
	valid := RuleInput{Code: "valid", RuleType: "amount_limit", Scene: "deposit", ThresholdMinor: pointer(int64(1)), Action: Allow, Enabled: true}
	cases := []struct {
		name   string
		mutate func(*RuleInput)
	}{
		{"tenant", func(r *RuleInput) {}},
		{"code", func(r *RuleInput) { r.Code = "" }},
		{"type", func(r *RuleInput) { r.RuleType = "unknown" }},
		{"scene", func(r *RuleInput) { r.Scene = "login" }},
		{"action", func(r *RuleInput) { r.Action = Action(9) }},
		{"threshold", func(r *RuleInput) { r.ThresholdMinor = pointer(int64(-1)) }},
		{"score", func(r *RuleInput) { r.Score = 101 }},
		{"amount extras", func(r *RuleInput) { r.WindowSeconds = pointer(int64(10)) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := valid
			tc.mutate(&input)
			tenant := "t1"
			if tc.name == "tenant" {
				tenant = ""
			}
			if _, err := store.CreateRule(context.Background(), tenant, input); err == nil {
				t.Fatal("invalid rule accepted")
			}
		})
	}

	velocity := RuleInput{Code: "velocity", RuleType: "velocity", Scene: "withdraw", SubjectType: "user", ThresholdCount: pointer(int64(3)), WindowSeconds: pointer(int64(60)), Action: Review, Enabled: true}
	if _, err := store.CreateRule(context.Background(), "t1", velocity); err != nil {
		t.Fatalf("valid velocity rule rejected: %v", err)
	}
	velocity.ThresholdCount = nil
	if _, err := store.CreateRule(context.Background(), "t1", velocity); err == nil {
		t.Fatal("velocity without threshold accepted")
	}
	blacklist := RuleInput{Code: "blacklist", RuleType: "blacklist", Scene: "bet", SubjectType: "ip", MatchValue: "203.0.113.1", Action: Deny, Enabled: true}
	if _, err := store.CreateRule(context.Background(), "t1", blacklist); err != nil {
		t.Fatalf("valid blacklist rejected: %v", err)
	}
	blacklist.SubjectType = ""
	if _, err := store.CreateRule(context.Background(), "t1", blacklist); err == nil {
		t.Fatal("blacklist without subject accepted")
	}
	sceneSwitch := RuleInput{Code: "scene-closed", RuleType: "scene_switch", Scene: "bet", MatchValue: "closed", Action: Deny, Enabled: true}
	if _, err := store.CreateRule(context.Background(), "t1", sceneSwitch); err != nil {
		t.Fatalf("valid scene switch rejected: %v", err)
	}
	sceneSwitch.MatchValue = "open"
	if _, err := store.CreateRule(context.Background(), "t1", sceneSwitch); err == nil {
		t.Fatal("invalid scene switch accepted")
	}
}

func TestUpdateRuleMissingIsError(t *testing.T) {
	store, _ := setupRisk(t)
	input := RuleInput{Code: "missing", RuleType: "amount_limit", Scene: "deposit", ThresholdMinor: pointer(int64(1)), Action: Allow, Enabled: true}
	_, err := store.UpdateRule(context.Background(), "t1", 999, input)
	if err == nil {
		t.Fatal("missing rule update succeeded")
	}
	if !errors.Is(err, ErrRuleNotFound) {
		t.Fatalf("error = %v, want ErrRuleNotFound", err)
	}
}
