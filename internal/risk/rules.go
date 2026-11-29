package risk

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	// ErrInvalidRule reports a malformed rule or inconsistent rule parameters.
	ErrInvalidRule = errors.New("risk: invalid rule")
	// ErrRuleNotFound reports a missing or foreign-tenant rule.
	ErrRuleNotFound = errors.New("risk: rule not found")
	// ErrRuleConflict reports a duplicate tenant/code.
	ErrRuleConflict = errors.New("risk: rule code already exists")
)

// Rule is an administratively managed risk rule.
type Rule struct {
	ID             int64     `json:"id"`
	TenantID       string    `json:"tenant_id"`
	Code           string    `json:"code"`
	RuleType       string    `json:"rule_type"`
	Scene          string    `json:"scene"`
	SubjectType    *string   `json:"subject_type"`
	ThresholdMinor *int64    `json:"threshold_minor"`
	ThresholdCount *int64    `json:"threshold_count"`
	WindowSeconds  *int64    `json:"window_seconds"`
	MatchValue     *string   `json:"match_value"`
	Action         Action    `json:"action"`
	Score          int       `json:"score"`
	Enabled        bool      `json:"enabled"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// RuleInput contains the mutable fields of a rule. Code is immutable after creation.
type RuleInput struct {
	Code           string `json:"code"`
	RuleType       string `json:"rule_type"`
	Scene          string `json:"scene"`
	SubjectType    string `json:"subject_type"`
	ThresholdMinor *int64 `json:"threshold_minor"`
	ThresholdCount *int64 `json:"threshold_count"`
	WindowSeconds  *int64 `json:"window_seconds"`
	MatchValue     string `json:"match_value"`
	Action         Action `json:"action"`
	Score          int    `json:"score"`
	Enabled        bool   `json:"enabled"`
}

// ListRules returns only the requested tenant's rules, optionally filtered by scene.
func (s *Store) ListRules(ctx context.Context, tenantID, scene string) ([]Rule, error) {
	if strings.TrimSpace(tenantID) == "" || !validScene(scene) {
		return nil, ErrInvalidRule
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, tenant_id, code, rule_type, scene, subject_type, threshold_minor,
		       threshold_count, window_seconds, match_value, action, score, enabled,
		       created_at, updated_at
		FROM risk_rules
		WHERE tenant_id = $1 AND ($2 = '' OR scene = $2)
		ORDER BY id`, tenantID, scene)
	if err != nil {
		return nil, fmt.Errorf("risk: list rules: %w", err)
	}
	defer rows.Close()
	rules := make([]Rule, 0)
	for rows.Next() {
		var rule Rule
		if err := scanRule(rows, &rule); err != nil {
			return nil, err
		}
		rules = append(rules, rule)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("risk: iterate rules: %w", err)
	}
	return rules, nil
}

// CreateRule validates and inserts one tenant-scoped rule.
func (s *Store) CreateRule(ctx context.Context, tenantID string, input RuleInput) (Rule, error) {
	if strings.TrimSpace(tenantID) == "" {
		return Rule{}, ErrInvalidRule
	}
	if err := validateRuleInput(input); err != nil {
		return Rule{}, err
	}
	var rule Rule
	err := s.pool.QueryRow(ctx, `
		INSERT INTO risk_rules (
			tenant_id, code, rule_type, scene, subject_type, threshold_minor,
			threshold_count, window_seconds, match_value, action, score, enabled
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
		RETURNING id, tenant_id, code, rule_type, scene, subject_type, threshold_minor,
		          threshold_count, window_seconds, match_value, action, score, enabled,
		          created_at, updated_at`,
		tenantID, input.Code, input.RuleType, input.Scene, nullableRuleString(input.SubjectType),
		nullableRuleInt(input.ThresholdMinor), nullableRuleInt(input.ThresholdCount),
		nullableRuleInt(input.WindowSeconds), nullableRuleString(input.MatchValue),
		input.Action, input.Score, input.Enabled).Scan(ruleValues(&rule)...)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return Rule{}, ErrRuleConflict
		}
		return Rule{}, fmt.Errorf("risk: create rule: %w", err)
	}
	return rule, nil
}

// UpdateRule replaces mutable rule fields while preserving its tenant and code.
func (s *Store) UpdateRule(ctx context.Context, tenantID string, id int64, input RuleInput) (Rule, error) {
	if strings.TrimSpace(tenantID) == "" || id <= 0 {
		return Rule{}, ErrInvalidRule
	}
	if err := validateRuleInput(input); err != nil {
		return Rule{}, err
	}
	var rule Rule
	err := s.pool.QueryRow(ctx, `
		UPDATE risk_rules SET rule_type=$3, scene=$4, subject_type=$5,
		       threshold_minor=$6, threshold_count=$7, window_seconds=$8,
		       match_value=$9, action=$10, score=$11, enabled=$12, updated_at=now()
		WHERE id=$1 AND tenant_id=$2
		RETURNING id, tenant_id, code, rule_type, scene, subject_type, threshold_minor,
		          threshold_count, window_seconds, match_value, action, score, enabled,
		          created_at, updated_at`,
		id, tenantID, input.RuleType, input.Scene, nullableRuleString(input.SubjectType),
		nullableRuleInt(input.ThresholdMinor), nullableRuleInt(input.ThresholdCount),
		nullableRuleInt(input.WindowSeconds), nullableRuleString(input.MatchValue),
		input.Action, input.Score, input.Enabled).Scan(ruleValues(&rule)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Rule{}, ErrRuleNotFound
	}
	if err != nil {
		return Rule{}, fmt.Errorf("risk: update rule: %w", err)
	}
	return rule, nil
}

// SetRuleEnabled changes only the enabled flag of a tenant's rule.
func (s *Store) SetRuleEnabled(ctx context.Context, tenantID string, id int64, enabled bool) error {
	if strings.TrimSpace(tenantID) == "" || id <= 0 {
		return ErrInvalidRule
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE risk_rules SET enabled=$3, updated_at=now()
		WHERE id=$1 AND tenant_id=$2`, id, tenantID, enabled)
	if err != nil {
		return fmt.Errorf("risk: set rule enabled: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrRuleNotFound
	}
	return nil
}

func validScene(scene string) bool {
	return scene == "" || scene == "deposit" || scene == "withdraw" || scene == "bet"
}

func validateRuleInput(input RuleInput) error {
	if input.Code == "" || len(input.Code) > 128 || strings.TrimSpace(input.Code) != input.Code {
		return ErrInvalidRule
	}
	if !validScene(input.Scene) || input.Scene == "" || (input.Action < Allow || input.Action > Deny) || input.Score < 0 || input.Score > 100 {
		return ErrInvalidRule
	}
	positive := func(value *int64) bool { return value != nil && *value > 0 }
	nonNegative := func(value *int64) bool { return value != nil && *value >= 0 }
	switch input.RuleType {
	case "amount_limit":
		if input.SubjectType != "" || !nonNegative(input.ThresholdMinor) || input.ThresholdCount != nil || input.WindowSeconds != nil || input.MatchValue != "" {
			return ErrInvalidRule
		}
	case "velocity":
		if input.SubjectType != "user" || input.ThresholdMinor != nil || !positive(input.ThresholdCount) || !positive(input.WindowSeconds) || input.MatchValue != "" {
			return ErrInvalidRule
		}
	case "blacklist":
		if input.SubjectType != "user" && input.SubjectType != "ip" && input.SubjectType != "device" || input.ThresholdMinor != nil || input.ThresholdCount != nil || input.WindowSeconds != nil || strings.TrimSpace(input.MatchValue) == "" {
			return ErrInvalidRule
		}
	case "scene_switch":
		if input.SubjectType != "" || input.ThresholdMinor != nil || input.ThresholdCount != nil || input.WindowSeconds != nil || input.MatchValue != "closed" {
			return ErrInvalidRule
		}
	default:
		return ErrInvalidRule
	}
	return nil
}

func nullableRuleString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func nullableRuleInt(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}

func ruleValues(rule *Rule) []any {
	return []any{&rule.ID, &rule.TenantID, &rule.Code, &rule.RuleType, &rule.Scene,
		&rule.SubjectType, &rule.ThresholdMinor, &rule.ThresholdCount, &rule.WindowSeconds,
		&rule.MatchValue, &rule.Action, &rule.Score, &rule.Enabled, &rule.CreatedAt, &rule.UpdatedAt}
}

func scanRule(row interface{ Scan(...any) error }, rule *Rule) error {
	if err := row.Scan(ruleValues(rule)...); err != nil {
		return fmt.Errorf("risk: scan rule: %w", err)
	}
	return nil
}
