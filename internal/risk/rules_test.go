package risk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func setupRuleStore(t *testing.T) (*Store, *pgxpool.Pool) {
	t.Helper()
	store, pool := setupRisk(t)
	runMigration(t, pool, "../../db/risk/migrations/002_rule_soft_delete.sql")
	return store, pool
}

func TestRuleCRUDAndTenantIsolation(t *testing.T) {
	store, pool := setupRuleStore(t)
	ctx := context.Background()
	threshold := int64(1000)
	created, err := store.CreateRule(ctx, "t1", RuleInput{
		Code: "amount-1", RuleType: "amount_limit", Scene: "withdraw",
		ThresholdMinor: &threshold, Action: Review, Score: 20, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.ID == 0 || created.TenantID != "t1" || created.Code != "amount-1" || created.RuleType != "amount_limit" ||
		created.Scene != "withdraw" || created.ThresholdMinor == nil || *created.ThresholdMinor != 1000 ||
		created.Action != Review || created.Score != 20 || !created.Enabled || created.CreatedAt.IsZero() {
		t.Fatalf("created rule = %+v", created)
	}
	listed, err := store.ListRules(ctx, "t1", "withdraw")
	if err != nil || len(listed) != 1 || listed[0].ID != created.ID {
		t.Fatalf("ListRules = %+v, %v", listed, err)
	}
	other, err := store.ListRules(ctx, "t2", "withdraw")
	if err != nil || len(other) != 0 {
		t.Fatalf("cross-tenant rules = %+v, %v", other, err)
	}

	disabled := false
	updated, err := store.UpdateRule(ctx, "t1", created.ID, RulePatch{Enabled: &disabled})
	if err != nil || updated.Enabled {
		t.Fatalf("UpdateRule = %+v, %v", updated, err)
	}
	if updated.ThresholdMinor == nil || *updated.ThresholdMinor != threshold {
		t.Fatalf("partial update discarded threshold: %+v", updated)
	}
	enabled, err := store.SetRuleEnabled(ctx, "t1", created.ID, true)
	if err != nil || !enabled.Enabled {
		t.Fatalf("SetRuleEnabled = %+v, %v", enabled, err)
	}

	if _, err := store.UpdateRule(ctx, "t2", created.ID, RulePatch{Enabled: &disabled}); !errors.Is(err, ErrRuleNotFound) {
		t.Fatalf("cross-tenant update error = %v, want ErrRuleNotFound", err)
	}
	if _, err := store.SetRuleEnabled(ctx, "t2", created.ID, false); !errors.Is(err, ErrRuleNotFound) {
		t.Fatalf("cross-tenant enable error = %v, want ErrRuleNotFound", err)
	}
	if err := store.DeleteRule(ctx, "t2", created.ID); !errors.Is(err, ErrRuleNotFound) {
		t.Fatalf("cross-tenant delete error = %v, want ErrRuleNotFound", err)
	}

	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	store = NewStore(pool, WithClock(newFakeClock(now)))
	if err := store.DeleteRule(ctx, "t1", created.ID); err != nil {
		t.Fatal(err)
	}
	listed, err = store.ListRules(ctx, "t1", "")
	if err != nil || len(listed) != 0 {
		t.Fatalf("soft-deleted rule still listed: %+v, %v", listed, err)
	}
	var deletedAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT deleted_at FROM risk_rules WHERE id=$1`, created.ID).Scan(&deletedAt); err != nil {
		t.Fatal(err)
	}
	if deletedAt == nil || !deletedAt.Equal(now) {
		t.Fatalf("deleted_at = %v, want %v", deletedAt, now)
	}
	if _, err := store.UpdateRule(ctx, "t1", created.ID, RulePatch{Enabled: &disabled}); !errors.Is(err, ErrRuleNotFound) {
		t.Fatalf("update deleted rule error = %v, want ErrRuleNotFound", err)
	}
	if _, err := store.SetRuleEnabled(ctx, "t1", created.ID, true); !errors.Is(err, ErrRuleNotFound) {
		t.Fatalf("enable deleted rule error = %v, want ErrRuleNotFound", err)
	}
	if err := store.DeleteRule(ctx, "t1", created.ID); !errors.Is(err, ErrRuleNotFound) {
		t.Fatalf("second delete error = %v, want ErrRuleNotFound", err)
	}
	if _, err := store.UpdateRule(ctx, "t1", created.ID+1000, RulePatch{Enabled: &disabled}); !errors.Is(err, ErrRuleNotFound) {
		t.Fatalf("missing update error = %v, want ErrRuleNotFound", err)
	}
}

func TestRuleCreateNormalizesTypeSpecificFields(t *testing.T) {
	store, _ := setupRuleStore(t)
	ctx := context.Background()
	threshold := int64(0)
	count := int64(2)
	window := int64(60)
	tests := []struct {
		name  string
		input RuleInput
		check func(*testing.T, Rule)
	}{
		{
			name: "amount limit clears unrelated fields",
			input: RuleInput{Code: "amount", RuleType: "amount_limit", Scene: "withdraw", SubjectType: "device",
				ThresholdMinor: &threshold, ThresholdCount: &count, WindowSeconds: &window, MatchValue: "ignored", Action: Allow},
			check: func(t *testing.T, rule Rule) {
				if rule.SubjectType != "" || rule.ThresholdCount != nil || rule.WindowSeconds != nil || rule.MatchValue != "" {
					t.Fatalf("amount rule retained unrelated fields: %+v", rule)
				}
			},
		},
		{
			name: "velocity fixes subject and clears unrelated fields",
			input: RuleInput{Code: "velocity", RuleType: "velocity", Scene: "bet", SubjectType: "device",
				ThresholdMinor: &threshold, ThresholdCount: &count, WindowSeconds: &window, MatchValue: "ignored", Action: Review},
			check: func(t *testing.T, rule Rule) {
				if rule.SubjectType != "user" || rule.ThresholdMinor != nil || rule.MatchValue != "" {
					t.Fatalf("velocity rule was not normalized: %+v", rule)
				}
			},
		},
		{
			name: "blacklist clears unrelated fields",
			input: RuleInput{Code: "blacklist", RuleType: "blacklist", Scene: "deposit", SubjectType: "ip",
				ThresholdMinor: &threshold, ThresholdCount: &count, WindowSeconds: &window, MatchValue: "203.0.113.1", Action: Deny},
			check: func(t *testing.T, rule Rule) {
				if rule.ThresholdMinor != nil || rule.ThresholdCount != nil || rule.WindowSeconds != nil {
					t.Fatalf("blacklist rule retained unrelated fields: %+v", rule)
				}
			},
		},
		{
			name: "scene switch clears unrelated fields",
			input: RuleInput{Code: "closed", RuleType: "scene_switch", Scene: "withdraw", SubjectType: "user",
				ThresholdMinor: &threshold, ThresholdCount: &count, WindowSeconds: &window, MatchValue: "closed", Action: Deny},
			check: func(t *testing.T, rule Rule) {
				if rule.SubjectType != "" || rule.ThresholdMinor != nil || rule.ThresholdCount != nil || rule.WindowSeconds != nil {
					t.Fatalf("scene switch retained unrelated fields: %+v", rule)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rule, err := store.CreateRule(ctx, "t1", tt.input)
			if err != nil {
				t.Fatal(err)
			}
			tt.check(t, rule)
		})
	}
}

func TestRuleValidation(t *testing.T) {
	store, _ := setupRuleStore(t)
	ctx := context.Background()
	threshold := int64(1000)
	count := int64(2)
	window := int64(60)
	base := RuleInput{Code: "valid", RuleType: "amount_limit", Scene: "withdraw", ThresholdMinor: &threshold, Action: Review, Score: 20, Enabled: true}
	tests := []struct {
		name   string
		mutate func(*RuleInput)
	}{
		{"missing tenant", func(*RuleInput) {}},
		{"missing code", func(r *RuleInput) { r.Code = " " }},
		{"illegal rule type", func(r *RuleInput) { r.RuleType = "unknown" }},
		{"omitted scene", func(r *RuleInput) { r.Scene = "" }},
		{"empty scene", func(r *RuleInput) { r.Scene = "" }},
		{"illegal scene", func(r *RuleInput) { r.Scene = "login" }},
		{"illegal action", func(r *RuleInput) { r.Action = 4 }},
		{"negative score", func(r *RuleInput) { r.Score = -1 }},
		{"score over 100", func(r *RuleInput) { r.Score = 101 }},
		{"amount threshold missing", func(r *RuleInput) { r.ThresholdMinor = nil }},
		{"negative amount threshold", func(r *RuleInput) { r.ThresholdMinor = pointer(int64(-1)) }},
		{"velocity count missing", func(r *RuleInput) {
			r.RuleType = "velocity"
			r.ThresholdMinor = nil
			r.WindowSeconds = &window
		}},
		{"velocity count zero", func(r *RuleInput) {
			r.RuleType = "velocity"
			r.ThresholdMinor = nil
			r.ThresholdCount, r.WindowSeconds = pointer(int64(0)), &window
		}},
		{"velocity window missing", func(r *RuleInput) {
			r.RuleType = "velocity"
			r.ThresholdMinor = nil
			r.ThresholdCount = &count
		}},
		{"velocity window zero", func(r *RuleInput) {
			r.RuleType = "velocity"
			r.ThresholdMinor = nil
			r.ThresholdCount, r.WindowSeconds = &count, pointer(int64(0))
		}},
		{"blacklist subject missing", func(r *RuleInput) {
			r.RuleType, r.ThresholdMinor, r.MatchValue = "blacklist", nil, "user-1"
		}},
		{"blacklist subject illegal", func(r *RuleInput) {
			r.RuleType, r.ThresholdMinor, r.SubjectType, r.MatchValue = "blacklist", nil, "email", "user-1"
		}},
		{"blacklist match missing", func(r *RuleInput) {
			r.RuleType, r.ThresholdMinor, r.SubjectType = "blacklist", nil, "user"
		}},
		{"scene switch match illegal", func(r *RuleInput) {
			r.RuleType, r.ThresholdMinor, r.MatchValue = "scene_switch", nil, "open"
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := base
			tt.mutate(&input)
			tenant := "t1"
			if tt.name == "missing tenant" {
				tenant = " "
			}
			if _, err := store.CreateRule(ctx, tenant, input); !errors.Is(err, ErrInvalidRule) {
				t.Fatalf("CreateRule error = %v, want ErrInvalidRule", err)
			}
		})
	}
	var countRules int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM risk_rules`).Scan(&countRules); err != nil {
		t.Fatal(err)
	}
	if countRules != 0 {
		t.Fatalf("invalid rules persisted: %d", countRules)
	}
}

func TestRuleUpdateOverlaysAndNormalizesPatch(t *testing.T) {
	store, _ := setupRuleStore(t)
	ctx := context.Background()
	created, err := store.CreateRule(ctx, "t1", RuleInput{
		Code: "change", RuleType: "amount_limit", Scene: "withdraw", ThresholdMinor: pointer(int64(1000)), Action: Review, Score: 20, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	newType, newCount, newWindow := "velocity", int64(3), int64(120)
	if _, err := store.UpdateRule(ctx, "t1", created.ID, RulePatch{RuleType: &newType}); !errors.Is(err, ErrInvalidRule) {
		t.Fatalf("incomplete type change error = %v, want ErrInvalidRule", err)
	}
	newCode, newScene, newAction, newScore := "changed", "bet", Deny, 0
	updated, err := store.UpdateRule(ctx, "t1", created.ID, RulePatch{
		Code: &newCode, RuleType: &newType, Scene: &newScene, ThresholdCount: &newCount, WindowSeconds: &newWindow,
		Action: &newAction, Score: &newScore, Enabled: pointer(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Code != "changed" || updated.RuleType != "velocity" || updated.Scene != "bet" || updated.SubjectType != "user" ||
		updated.ThresholdMinor != nil || updated.ThresholdCount == nil || *updated.ThresholdCount != 3 ||
		updated.WindowSeconds == nil || *updated.WindowSeconds != 120 || updated.Action != Deny || updated.Score != 0 || updated.Enabled {
		t.Fatalf("updated rule = %+v", updated)
	}
	emptyMatch := ""
	updated, err = store.UpdateRule(ctx, "t1", created.ID, RulePatch{MatchValue: &emptyMatch})
	if err != nil || updated.MatchValue != "" {
		t.Fatalf("empty no-op patch = %+v, %v", updated, err)
	}
	if _, err := store.UpdateRule(ctx, "t1", created.ID, RulePatch{Scene: pointer("login")}); !errors.Is(err, ErrInvalidRule) {
		t.Fatalf("invalid scene patch error = %v, want ErrInvalidRule", err)
	}
	emptyScene := ""
	if _, err := store.UpdateRule(ctx, "t1", created.ID, RulePatch{Scene: &emptyScene}); !errors.Is(err, ErrInvalidRule) {
		t.Fatalf("empty scene patch error = %v, want ErrInvalidRule", err)
	}
	var persistedScene string
	if err := store.pool.QueryRow(ctx, `SELECT scene FROM risk_rules WHERE id=$1`, created.ID).Scan(&persistedScene); err != nil {
		t.Fatal(err)
	}
	if persistedScene != "bet" {
		t.Fatalf("invalid scene patches changed persisted scene to %q", persistedScene)
	}
}

func TestRuleListFiltersSceneAndOrdersByID(t *testing.T) {
	store, _ := setupRuleStore(t)
	ctx := context.Background()
	for _, scene := range []string{"withdraw", "bet", "deposit"} {
		if _, err := store.CreateRule(ctx, "t1", RuleInput{Code: scene, RuleType: "amount_limit", Scene: scene, ThresholdMinor: pointer(int64(1)), Action: Allow}); err != nil {
			t.Fatal(err)
		}
	}
	all, err := store.ListRules(ctx, "t1", "")
	if err != nil || len(all) != 3 {
		t.Fatalf("all rules = %+v, %v", all, err)
	}
	for i := 1; i < len(all); i++ {
		if all[i-1].ID >= all[i].ID {
			t.Fatalf("rules not ordered by ID: %+v", all)
		}
	}
	withdraw, err := store.ListRules(ctx, "t1", "withdraw")
	if err != nil || len(withdraw) != 1 || withdraw[0].Scene != "withdraw" {
		t.Fatalf("withdraw rules = %+v, %v", withdraw, err)
	}
	if _, err := store.ListRules(ctx, "t1", "login"); !errors.Is(err, ErrInvalidRule) {
		t.Fatalf("invalid list scene error = %v, want ErrInvalidRule", err)
	}
}

func TestNewStoreWithSchemaValidatesAndIsolatesTables(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, riskDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStoreWithSchema(nil, "risk"); err == nil {
		t.Fatal("nil pool accepted")
	}
	for _, schema := range []string{"", "bad-schema", `risk"; DROP SCHEMA public CASCADE; --`, strings.Repeat("a", 64)} {
		if _, err := NewStoreWithSchema(pool, schema); err == nil {
			t.Fatalf("invalid schema %q accepted", schema)
		}
	}
	const schema = "adm_risk_rule_store"
	if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q;`, schema, schema)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE;`, schema)); err != nil {
			t.Errorf("drop schema: %v", err)
		}
	})
	qualifiedPool, err := pgxpool.ParseConfig(riskDSN)
	if err != nil {
		t.Fatal(err)
	}
	qualifiedPool.ConnConfig.RuntimeParams["search_path"] = schema
	migrationPool, err := pgxpool.NewWithConfig(ctx, qualifiedPool)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"../../db/risk/migrations/001_init.sql", "../../db/risk/migrations/002_rule_soft_delete.sql"} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := migrationPool.Exec(ctx, string(data)); err != nil {
			migrationPool.Close()
			t.Fatal(err)
		}
	}
	migrationPool.Close()
	store, err := NewStoreWithSchema(pool, schema)
	if err != nil {
		t.Fatal(err)
	}
	req := validRequest()
	if err := store.RecordEvent(ctx, req); err != nil {
		t.Fatalf("schema-qualified RecordEvent: %v", err)
	}
	rule, err := store.CreateRule(ctx, req.TenantID, RuleInput{
		Code: "qualified", RuleType: "amount_limit", Scene: req.Scene, ThresholdMinor: pointer(int64(1)), Action: Deny, Score: 10, Enabled: true,
	})
	if err != nil {
		t.Fatalf("schema-qualified CreateRule: %v", err)
	}
	decision, err := store.Evaluate(ctx, req)
	if err != nil || decision.Action != Deny || len(decision.RuleIDs) != 1 || decision.RuleIDs[0] != rule.ID {
		t.Fatalf("schema-qualified Evaluate = %+v, %v", decision, err)
	}
	velocityReq := validRequest()
	velocityReq.TenantID, velocityReq.Scene = "velocity-tenant", "bet"
	if err := store.RecordEvent(ctx, velocityReq); err != nil {
		t.Fatalf("schema-qualified velocity RecordEvent: %v", err)
	}
	velocityRule, err := store.CreateRule(ctx, velocityReq.TenantID, RuleInput{
		Code: "velocity-qualified", RuleType: "velocity", Scene: velocityReq.Scene,
		ThresholdCount: pointer(int64(1)), WindowSeconds: pointer(int64(60)), Action: Review, Score: 15, Enabled: true,
	})
	if err != nil {
		t.Fatalf("schema-qualified velocity CreateRule: %v", err)
	}
	velocityDecision, err := store.Evaluate(ctx, velocityReq)
	if err != nil || velocityDecision.Action != Review || len(velocityDecision.RuleIDs) != 1 || velocityDecision.RuleIDs[0] != velocityRule.ID {
		t.Fatalf("schema-qualified velocity Evaluate = %+v, %v", velocityDecision, err)
	}
	if err := store.DeleteRule(ctx, req.TenantID, rule.ID); err != nil {
		t.Fatal(err)
	}
	var publicRules int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM public.risk_rules`).Scan(&publicRules); err == nil && publicRules != 0 {
		t.Fatalf("schema-qualified operations leaked into public: %d rules", publicRules)
	}
}

func TestEvaluateIgnoresSoftDeleted(t *testing.T) {
	store, pool := setupRuleStore(t)
	ruleID := addRule(t, pool, ruleParams{
		TenantID: "tenant-1", Code: "deleted", RuleType: "amount_limit", Scene: "withdraw",
		ThresholdMinor: pointer(int64(1)), Action: Deny, Score: 90, Enabled: true,
	})
	decision, err := store.Evaluate(context.Background(), validRequest())
	if err != nil || decision.Action != Deny {
		t.Fatalf("decision before delete = %+v, %v", decision, err)
	}
	if _, err := pool.Exec(context.Background(), `UPDATE risk_rules SET deleted_at = now() WHERE id = $1`, ruleID); err != nil {
		t.Fatal(err)
	}
	decision, err = store.Evaluate(context.Background(), validRequest())
	if err != nil || decision.Action != Allow || decision.Score != 0 || len(decision.RuleIDs) != 0 {
		t.Fatalf("decision after delete = %+v, %v", decision, err)
	}
}
