package risk

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

type riskRule struct {
	id             int64
	ruleType       string
	subjectType    sql.NullString
	thresholdMinor sql.NullInt64
	thresholdCount sql.NullInt64
	windowSeconds  sql.NullInt64
	matchValue     sql.NullString
	action         Action
	score          int
}

// Evaluate reads enabled rules and historical events, then persists the decision.
func (s *Store) Evaluate(ctx context.Context, req Request) (Decision, error) {
	if err := validateRequest(req); err != nil {
		return Decision{}, err
	}
	now := s.clock.Now().UTC()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadWrite})
	if err != nil {
		return Decision{}, fmt.Errorf("risk: begin evaluation: %w", err)
	}
	defer tx.Rollback(ctx)

	rules, err := s.loadRules(ctx, tx, req.TenantID, req.Scene)
	if err != nil {
		return Decision{}, err
	}
	decision := Decision{Action: Allow, RuleIDs: make([]int64, 0)}
	for _, rule := range rules {
		matched, err := rule.matches(ctx, tx, s, req, now)
		if err != nil {
			return Decision{}, err
		}
		if !matched {
			continue
		}
		decision.RuleIDs = append(decision.RuleIDs, rule.id)
		if rule.action > decision.Action {
			decision.Action = rule.action
		}
		if rule.score > 100-decision.Score {
			decision.Score = 100
		} else {
			decision.Score += rule.score
		}
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO `+s.table("risk_decisions")+` (
			tenant_id, user_id, ip, device_id, scene, amount_minor, currency,
			score, action, matched_rule_ids, evaluated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		req.TenantID, req.UserID, req.IP, req.DeviceID, req.Scene, req.AmountMinor, req.Currency,
		decision.Score, decision.Action, decision.RuleIDs, now,
	); err != nil {
		return Decision{}, fmt.Errorf("risk: persist decision: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Decision{}, fmt.Errorf("risk: commit decision: %w", err)
	}
	return decision, nil
}

func (s *Store) loadRules(ctx context.Context, tx pgx.Tx, tenantID, scene string) ([]riskRule, error) {
	rows, err := tx.Query(ctx, `
		SELECT id, rule_type, subject_type, threshold_minor, threshold_count,
		       window_seconds, match_value, action, score
		FROM `+s.table("risk_rules")+`
		WHERE tenant_id = $1 AND scene = $2 AND enabled AND deleted_at IS NULL
		ORDER BY id`, tenantID, scene)
	if err != nil {
		return nil, fmt.Errorf("risk: load rules: %w", err)
	}
	defer rows.Close()

	var rules []riskRule
	for rows.Next() {
		var rule riskRule
		if err := rows.Scan(
			&rule.id, &rule.ruleType, &rule.subjectType, &rule.thresholdMinor,
			&rule.thresholdCount, &rule.windowSeconds, &rule.matchValue, &rule.action, &rule.score,
		); err != nil {
			return nil, fmt.Errorf("risk: scan rule: %w", err)
		}
		rules = append(rules, rule)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("risk: iterate rules: %w", err)
	}
	return rules, nil
}

func (r riskRule) matches(ctx context.Context, tx pgx.Tx, store *Store, req Request, now time.Time) (bool, error) {
	switch r.ruleType {
	case "amount_limit":
		return req.AmountMinor > r.thresholdMinor.Int64, nil
	case "velocity":
		var count int64
		if err := tx.QueryRow(ctx, `
			SELECT count(*)
			FROM `+store.table("risk_events")+`
			WHERE tenant_id = $1 AND user_id = $2 AND scene = $3 AND currency = $4
			  AND occurred_at > $5::timestamptz - ($6::double precision * interval '1 second')
			  AND occurred_at <= $5::timestamptz`,
			req.TenantID, req.UserID, req.Scene, req.Currency, now, r.windowSeconds.Int64,
		).Scan(&count); err != nil {
			return false, fmt.Errorf("risk: count velocity events: %w", err)
		}
		return count >= r.thresholdCount.Int64, nil
	case "blacklist":
		var value string
		switch r.subjectType.String {
		case "user":
			value = req.UserID
		case "ip":
			value = req.IP
		case "device":
			value = req.DeviceID
		}
		return value != "" && value == r.matchValue.String, nil
	case "scene_switch":
		return r.matchValue.String == "closed", nil
	default:
		return false, fmt.Errorf("risk: unsupported rule type %q", r.ruleType)
	}
}
