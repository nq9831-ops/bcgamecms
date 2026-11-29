package risk

import (
	"context"
	"net/url"
	"testing"
)

func TestRiskTestDSNForcesExclusiveSchema(t *testing.T) {
	dsn := riskTestDSN(t, "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=public")
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse normalized DSN: %v", err)
	}
	if got := parsed.Query().Get("search_path"); got != "adm_risk" {
		t.Fatalf("search_path = %q, want adm_risk", got)
	}
}

func TestMigrationRejectsInvalidRules(t *testing.T) {
	_, pool := setupRisk(t)
	tests := []struct {
		name  string
		query string
	}{
		{
			name:  "unknown rule type",
			query: `INSERT INTO risk_rules (tenant_id, code, rule_type, scene, match_value, action) VALUES ('t1', 'r1', 'unknown', 'bet', 'closed', 3)`,
		},
		{
			name:  "amount rule without threshold",
			query: `INSERT INTO risk_rules (tenant_id, code, rule_type, scene, action) VALUES ('t1', 'r1', 'amount_limit', 'bet', 3)`,
		},
		{
			name:  "negative amount threshold",
			query: `INSERT INTO risk_rules (tenant_id, code, rule_type, scene, threshold_minor, action) VALUES ('t1', 'r1', 'amount_limit', 'bet', -1, 3)`,
		},
		{
			name:  "velocity rule without count",
			query: `INSERT INTO risk_rules (tenant_id, code, rule_type, scene, subject_type, window_seconds, action) VALUES ('t1', 'r1', 'velocity', 'bet', 'user', 60, 3)`,
		},
		{
			name:  "velocity rule with zero window",
			query: `INSERT INTO risk_rules (tenant_id, code, rule_type, scene, subject_type, threshold_count, window_seconds, action) VALUES ('t1', 'r1', 'velocity', 'bet', 'user', 2, 0, 3)`,
		},
		{
			name:  "blacklist rule without subject",
			query: `INSERT INTO risk_rules (tenant_id, code, rule_type, scene, match_value, action) VALUES ('t1', 'r1', 'blacklist', 'bet', 'user-1', 3)`,
		},
		{
			name:  "blacklist rule with empty value",
			query: `INSERT INTO risk_rules (tenant_id, code, rule_type, scene, subject_type, match_value, action) VALUES ('t1', 'r1', 'blacklist', 'bet', 'user', '', 3)`,
		},
		{
			name:  "open scene switch is not a blocking rule",
			query: `INSERT INTO risk_rules (tenant_id, code, rule_type, scene, match_value, action) VALUES ('t1', 'r1', 'scene_switch', 'bet', 'open', 3)`,
		},
		{
			name:  "invalid action",
			query: `INSERT INTO risk_rules (tenant_id, code, rule_type, scene, threshold_minor, action) VALUES ('t1', 'r1', 'amount_limit', 'bet', 1, 4)`,
		},
		{
			name:  "negative score",
			query: `INSERT INTO risk_rules (tenant_id, code, rule_type, scene, threshold_minor, action, score) VALUES ('t1', 'r1', 'amount_limit', 'bet', 1, 3, -1)`,
		},
		{
			name:  "invalid scene",
			query: `INSERT INTO risk_rules (tenant_id, code, rule_type, scene, threshold_minor, action) VALUES ('t1', 'r1', 'amount_limit', 'login', 1, 3)`,
		},
		{
			name:  "empty tenant",
			query: `INSERT INTO risk_rules (tenant_id, code, rule_type, scene, threshold_minor, action) VALUES ('', 'r1', 'amount_limit', 'bet', 1, 3)`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := pool.Exec(context.Background(), tt.query); err == nil {
				t.Fatal("invalid rule was accepted")
			}
		})
	}
}

func TestMigrationRejectsInvalidEvents(t *testing.T) {
	_, pool := setupRisk(t)
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO risk_events (tenant_id, user_id, scene, amount_minor, currency, occurred_at)
		VALUES ('t1', 'u1', 'deposit', 0, 'CNY', now())`); err == nil {
		t.Fatal("zero-amount event was accepted")
	}
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO risk_events (tenant_id, user_id, scene, amount_minor, currency, occurred_at)
		VALUES ('t1', 'u1', 'login', 1, 'CNY', now())`); err == nil {
		t.Fatal("unknown-scene event was accepted")
	}
}
