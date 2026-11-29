package risk

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

var (
	// ErrRuleNotFound means no active rule belongs to the requested tenant.
	ErrRuleNotFound = errors.New("risk: rule not found")
	// ErrInvalidRule means a rule or patch violates the rule contract.
	ErrInvalidRule = errors.New("risk: invalid rule")
)

// Rule is a tenant-scoped risk rule returned by the management API.
type Rule struct {
	ID             int64      `json:"id"`
	TenantID       string     `json:"tenant_id"`
	Code           string     `json:"code"`
	RuleType       string     `json:"rule_type"`
	Scene          string     `json:"scene"`
	SubjectType    string     `json:"subject_type,omitempty"`
	ThresholdMinor *int64     `json:"threshold_minor,omitempty"`
	ThresholdCount *int64     `json:"threshold_count,omitempty"`
	WindowSeconds  *int64     `json:"window_seconds,omitempty"`
	MatchValue     string     `json:"match_value,omitempty"`
	Action         Action     `json:"action"`
	Score          int        `json:"score"`
	Enabled        bool       `json:"enabled"`
	CreatedAt      time.Time  `json:"created_at"`
	DeletedAt      *time.Time `json:"deleted_at,omitempty"`
}

// RuleInput contains the fields accepted when creating a rule.
type RuleInput struct {
	Code           string `json:"code"`
	RuleType       string `json:"rule_type"`
	Scene          string `json:"scene"`
	SubjectType    string `json:"subject_type,omitempty"`
	ThresholdMinor *int64 `json:"threshold_minor,omitempty"`
	ThresholdCount *int64 `json:"threshold_count,omitempty"`
	WindowSeconds  *int64 `json:"window_seconds,omitempty"`
	MatchValue     string `json:"match_value,omitempty"`
	Action         Action `json:"action"`
	Score          int    `json:"score"`
	Enabled        bool   `json:"enabled"`
}

// RulePatch contains only the fields to overlay on an existing rule.
type RulePatch struct {
	Code           *string `json:"code,omitempty"`
	RuleType       *string `json:"rule_type,omitempty"`
	Scene          *string `json:"scene,omitempty"`
	SubjectType    *string `json:"subject_type,omitempty"`
	ThresholdMinor *int64  `json:"threshold_minor,omitempty"`
	ThresholdCount *int64  `json:"threshold_count,omitempty"`
	WindowSeconds  *int64  `json:"window_seconds,omitempty"`
	MatchValue     *string `json:"match_value,omitempty"`
	Action         *Action `json:"action,omitempty"`
	Score          *int    `json:"score,omitempty"`
	Enabled        *bool   `json:"enabled,omitempty"`
}

const ruleColumns = `id, tenant_id, code, rule_type, scene, subject_type, threshold_minor,
	threshold_count, window_seconds, match_value, action, score, enabled, created_at, deleted_at`

// CreateRule validates and persists a rule for tenantID.
func (s *Store) CreateRule(ctx context.Context, tenantID string, input RuleInput) (Rule, error) {
	tenantID = strings.TrimSpace(tenantID)
	input, err := normalizeRuleInput(input)
	if err != nil {
		return Rule{}, err
	}
	if tenantID == "" {
		return Rule{}, fmt.Errorf("%w: tenant_id is required", ErrInvalidRule)
	}
	var rule Rule
	err = scanRule(s.pool.QueryRow(ctx, `
		INSERT INTO `+s.table("risk_rules")+`
			(tenant_id, code, rule_type, scene, subject_type, threshold_minor,
			 threshold_count, window_seconds, match_value, action, score, enabled)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
		RETURNING `+ruleColumns,
		tenantID, input.Code, input.RuleType, input.Scene, nullableRuleString(input.SubjectType),
		input.ThresholdMinor, input.ThresholdCount, input.WindowSeconds, nullableRuleString(input.MatchValue),
		input.Action, input.Score, input.Enabled,
	), &rule)
	if err != nil {
		return Rule{}, fmt.Errorf("risk: create rule: %w", err)
	}
	return rule, nil
}

// ListRules returns active rules for a tenant, optionally restricted to one scene.
func (s *Store) ListRules(ctx context.Context, tenantID, scene string) ([]Rule, error) {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return nil, fmt.Errorf("%w: tenant_id is required", ErrInvalidRule)
	}
	if err := validateRuleScene(scene); err != nil {
		return nil, err
	}
	query := `SELECT ` + ruleColumns + ` FROM ` + s.table("risk_rules") +
		` WHERE tenant_id = $1 AND deleted_at IS NULL`
	args := []any{tenantID}
	if scene != "" {
		args = append(args, scene)
		query += ` AND scene = $2`
	}
	query += ` ORDER BY id`
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("risk: list rules: %w", err)
	}
	defer rows.Close()
	rules := make([]Rule, 0)
	for rows.Next() {
		var rule Rule
		if err := scanRule(rows, &rule); err != nil {
			return nil, fmt.Errorf("risk: scan rule: %w", err)
		}
		rules = append(rules, rule)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("risk: iterate rules: %w", err)
	}
	return rules, nil
}

// UpdateRule locks an active rule, overlays non-nil fields, normalizes and validates it.
func (s *Store) UpdateRule(ctx context.Context, tenantID string, id int64, patch RulePatch) (Rule, error) {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return Rule{}, fmt.Errorf("%w: tenant_id is required", ErrInvalidRule)
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Rule{}, fmt.Errorf("risk: begin rule update: %w", err)
	}
	defer tx.Rollback(ctx)
	var current Rule
	err = scanRule(tx.QueryRow(ctx, `SELECT `+ruleColumns+` FROM `+s.table("risk_rules")+
		` WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL FOR UPDATE`, tenantID, id), &current)
	if errors.Is(err, pgx.ErrNoRows) {
		return Rule{}, ErrRuleNotFound
	}
	if err != nil {
		return Rule{}, fmt.Errorf("risk: load rule for update: %w", err)
	}
	input, err := current.input()
	if err != nil {
		return Rule{}, err
	}
	applyRulePatch(&input, patch)
	input, err = normalizeRuleInput(input)
	if err != nil {
		return Rule{}, err
	}
	var updated Rule
	err = scanRule(tx.QueryRow(ctx, `UPDATE `+s.table("risk_rules")+`
		SET code = $1, rule_type = $2, scene = $3, subject_type = $4,
		    threshold_minor = $5, threshold_count = $6, window_seconds = $7,
		    match_value = $8, action = $9, score = $10, enabled = $11
		WHERE tenant_id = $12 AND id = $13 AND deleted_at IS NULL
		RETURNING `+ruleColumns,
		input.Code, input.RuleType, input.Scene, nullableRuleString(input.SubjectType),
		input.ThresholdMinor, input.ThresholdCount, input.WindowSeconds, nullableRuleString(input.MatchValue),
		input.Action, input.Score, input.Enabled, tenantID, id,
	), &updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return Rule{}, ErrRuleNotFound
	}
	if err != nil {
		return Rule{}, fmt.Errorf("risk: update rule: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Rule{}, fmt.Errorf("risk: commit rule update: %w", err)
	}
	return updated, nil
}

// SetRuleEnabled enables or disables an active tenant-scoped rule.
func (s *Store) SetRuleEnabled(ctx context.Context, tenantID string, id int64, enabled bool) (Rule, error) {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return Rule{}, fmt.Errorf("%w: tenant_id is required", ErrInvalidRule)
	}
	var rule Rule
	err := scanRule(s.pool.QueryRow(ctx, `UPDATE `+s.table("risk_rules")+`
		SET enabled = $1 WHERE tenant_id = $2 AND id = $3 AND deleted_at IS NULL
		RETURNING `+ruleColumns, enabled, tenantID, id), &rule)
	if errors.Is(err, pgx.ErrNoRows) {
		return Rule{}, ErrRuleNotFound
	}
	if err != nil {
		return Rule{}, fmt.Errorf("risk: set rule enabled: %w", err)
	}
	return rule, nil
}

// DeleteRule soft-deletes an active tenant-scoped rule.
func (s *Store) DeleteRule(ctx context.Context, tenantID string, id int64) error {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return fmt.Errorf("%w: tenant_id is required", ErrInvalidRule)
	}
	result, err := s.pool.Exec(ctx, `UPDATE `+s.table("risk_rules")+`
		SET deleted_at = $1 WHERE tenant_id = $2 AND id = $3 AND deleted_at IS NULL`,
		s.clock.Now().UTC(), tenantID, id)
	if err != nil {
		return fmt.Errorf("risk: delete rule: %w", err)
	}
	if result.RowsAffected() == 0 {
		return ErrRuleNotFound
	}
	return nil
}

func normalizeRuleInput(input RuleInput) (RuleInput, error) {
	input.Code = strings.TrimSpace(input.Code)
	input.SubjectType = strings.TrimSpace(input.SubjectType)
	input.MatchValue = strings.TrimSpace(input.MatchValue)
	if input.Code == "" {
		return RuleInput{}, fmt.Errorf("%w: code is required", ErrInvalidRule)
	}
	if input.Scene == "" {
		return RuleInput{}, fmt.Errorf("%w: scene is required", ErrInvalidRule)
	}
	if err := validateRuleScene(input.Scene); err != nil {
		return RuleInput{}, err
	}
	if input.Action < Allow || input.Action > Deny {
		return RuleInput{}, fmt.Errorf("%w: action must be 1, 2 or 3", ErrInvalidRule)
	}
	if input.Score < 0 || input.Score > 100 {
		return RuleInput{}, fmt.Errorf("%w: score must be between 0 and 100", ErrInvalidRule)
	}

	switch input.RuleType {
	case "amount_limit":
		input.SubjectType, input.MatchValue = "", ""
		input.ThresholdCount, input.WindowSeconds = nil, nil
		if input.ThresholdMinor == nil || *input.ThresholdMinor < 0 {
			return RuleInput{}, fmt.Errorf("%w: threshold_minor must be non-negative", ErrInvalidRule)
		}
	case "velocity":
		input.SubjectType = "user"
		input.ThresholdMinor, input.MatchValue = nil, ""
		if input.ThresholdCount == nil || *input.ThresholdCount <= 0 {
			return RuleInput{}, fmt.Errorf("%w: threshold_count must be positive", ErrInvalidRule)
		}
		if input.WindowSeconds == nil || *input.WindowSeconds <= 0 {
			return RuleInput{}, fmt.Errorf("%w: window_seconds must be positive", ErrInvalidRule)
		}
	case "blacklist":
		switch input.SubjectType {
		case "user", "ip", "device":
		default:
			return RuleInput{}, fmt.Errorf("%w: blacklist subject_type must be user, ip or device", ErrInvalidRule)
		}
		input.ThresholdMinor, input.ThresholdCount, input.WindowSeconds = nil, nil, nil
		if input.MatchValue == "" {
			return RuleInput{}, fmt.Errorf("%w: match_value is required", ErrInvalidRule)
		}
	case "scene_switch":
		input.SubjectType = ""
		input.ThresholdMinor, input.ThresholdCount, input.WindowSeconds = nil, nil, nil
		if input.MatchValue != "closed" {
			return RuleInput{}, fmt.Errorf("%w: scene_switch match_value must be closed", ErrInvalidRule)
		}
	default:
		return RuleInput{}, fmt.Errorf("%w: unsupported rule_type %q", ErrInvalidRule, input.RuleType)
	}
	return input, nil
}

func validateRuleScene(scene string) error {
	switch scene {
	case "", "deposit", "withdraw", "bet":
		return nil
	default:
		return fmt.Errorf("%w: unsupported scene %q", ErrInvalidRule, scene)
	}
}

func nullableRuleString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

type rowScanner interface {
	Scan(...any) error
}

func scanRule(row rowScanner, rule *Rule) error {
	var subjectType, matchValue sql.NullString
	values := ruleValues(rule)
	values[5], values[9] = &subjectType, &matchValue
	if err := row.Scan(values...); err != nil {
		return err
	}
	rule.SubjectType, rule.MatchValue = subjectType.String, matchValue.String
	return nil
}

func ruleValues(rule *Rule) []any {
	return []any{
		&rule.ID, &rule.TenantID, &rule.Code, &rule.RuleType, &rule.Scene, &rule.SubjectType,
		&rule.ThresholdMinor, &rule.ThresholdCount, &rule.WindowSeconds, &rule.MatchValue,
		&rule.Action, &rule.Score, &rule.Enabled, &rule.CreatedAt, &rule.DeletedAt,
	}
}

func (r Rule) input() (RuleInput, error) {
	if r.Action < Allow || r.Action > Deny {
		return RuleInput{}, fmt.Errorf("%w: stored action is invalid", ErrInvalidRule)
	}
	return RuleInput{
		Code: r.Code, RuleType: r.RuleType, Scene: r.Scene, SubjectType: r.SubjectType,
		ThresholdMinor: r.ThresholdMinor, ThresholdCount: r.ThresholdCount, WindowSeconds: r.WindowSeconds,
		MatchValue: r.MatchValue, Action: r.Action, Score: r.Score, Enabled: r.Enabled,
	}, nil
}

func applyRulePatch(input *RuleInput, patch RulePatch) {
	if patch.Code != nil {
		input.Code = *patch.Code
	}
	if patch.RuleType != nil {
		input.RuleType = *patch.RuleType
	}
	if patch.Scene != nil {
		input.Scene = *patch.Scene
	}
	if patch.SubjectType != nil {
		input.SubjectType = *patch.SubjectType
	}
	if patch.ThresholdMinor != nil {
		input.ThresholdMinor = patch.ThresholdMinor
	}
	if patch.ThresholdCount != nil {
		input.ThresholdCount = patch.ThresholdCount
	}
	if patch.WindowSeconds != nil {
		input.WindowSeconds = patch.WindowSeconds
	}
	if patch.MatchValue != nil {
		input.MatchValue = *patch.MatchValue
	}
	if patch.Action != nil {
		input.Action = *patch.Action
	}
	if patch.Score != nil {
		input.Score = *patch.Score
	}
	if patch.Enabled != nil {
		input.Enabled = *patch.Enabled
	}
}
