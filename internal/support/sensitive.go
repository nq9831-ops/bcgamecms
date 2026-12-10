package support

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

var sensitiveRules = []struct {
	kind     string
	action   string
	keywords []string
}{
	{kind: "threat", action: "escalate", keywords: []string{"威胁", "杀你", "kill you"}},
	{kind: "money_laundering", action: "escalate", keywords: []string{"洗钱", "money laundering"}},
	{kind: "self_harm", action: "escalate", keywords: []string{"自残", "自杀", "self harm"}},
	{kind: "social_engineering", action: "alert", keywords: []string{"验证码", "收款账户", "改银行卡", "verification code"}},
}

// AnalyzeMessage detects escalation keywords and social-engineering prompts.
func AnalyzeMessage(text string) []SensitiveHit {
	lower := strings.ToLower(text)
	hits := make([]SensitiveHit, 0)
	seen := map[string]bool{}
	for _, rule := range sensitiveRules {
		for _, keyword := range rule.keywords {
			if !strings.Contains(lower, strings.ToLower(keyword)) {
				continue
			}
			key := rule.kind + ":" + keyword
			if seen[key] {
				continue
			}
			seen[key] = true
			hits = append(hits, SensitiveHit{Kind: rule.kind, Keyword: keyword, Action: rule.action})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Kind < hits[j].Kind })
	return hits
}

func (s *Store) markFalsePositiveHandler(w http.ResponseWriter, r *http.Request) {
	identity, ok := AgentFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden", "agent identity required")
		return
	}
	var req struct {
		AlertID int64  `json:"alert_id"`
		Reason  string `json:"reason"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if req.AlertID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid_request", "alert_id is required")
		return
	}
	if err := s.MarkFalsePositive(r.Context(), identity.TenantID, r.PathValue("id"), req.AlertID, req.Reason, identity.AgentID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "not_found", "alert not found")
			return
		}
		s.databaseError(w, "mark false positive", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"false_positive": true})
}

// MarkFalsePositive records an analyst decision and keeps the original alert for audit.
func (s *Store) MarkFalsePositive(ctx context.Context, tenantID, sessionID string, alertID int64, reason, actorID string) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE `+s.table("support_session_alerts")+`
		SET false_positive = true, detail = coalesce(detail, '') || $1
		WHERE tenant_id = $2 AND session_id = $3 AND id = $4`,
		" / false_positive: "+reason, tenantID, sessionID, alertID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	if err := s.auditTx(ctx, tx, tenantID, sessionID, ActorAgent, actorID, "alert_false_positive", map[string]any{
		"alert_id": alertID, "reason": reason,
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) listAlertsHandler(w http.ResponseWriter, r *http.Request) {
	tenantID := sessionScopeTenant(r)
	if tenantID == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "identity required")
		return
	}
	if _, ok := AgentFromContext(r.Context()); !ok {
		session, err := s.GetSession(r.Context(), tenantID, r.PathValue("id"))
		if errors.Is(err, ErrSessionNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "session not found")
			return
		}
		if err != nil {
			s.databaseError(w, "get session", err)
			return
		}
		if _, ok := s.authorizeSession(r, session); !ok {
			writeError(w, http.StatusForbidden, "forbidden", "session access denied")
			return
		}
	}
	alerts, err := s.ListAlerts(r.Context(), tenantID, r.PathValue("id"))
	if err != nil {
		s.databaseError(w, "list alerts", err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Items []SessionAlert `json:"items"`
	}{Items: alerts})
}

// ListAlerts returns escalation and anti-social-engineering alerts for a session.
func (s *Store) ListAlerts(ctx context.Context, tenantID, sessionID string) ([]SessionAlert, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, tenant_id, session_id, message_id, kind, keyword,
		severity, coalesce(detail, ''), false_positive, created_at
		FROM `+s.table("support_session_alerts")+`
		WHERE tenant_id = $1 AND session_id = $2 ORDER BY id`, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	alerts := make([]SessionAlert, 0)
	for rows.Next() {
		var alert SessionAlert
		if err := rows.Scan(&alert.ID, &alert.TenantID, &alert.SessionID, &alert.MessageID, &alert.Kind,
			&alert.Keyword, &alert.Severity, &alert.Detail, &alert.FalsePositive, &alert.CreatedAt); err != nil {
			return nil, err
		}
		alerts = append(alerts, alert)
	}
	return alerts, rows.Err()
}

// EscalateSession marks a session for supervisor review without changing ownership.
func (s *Store) EscalateSession(ctx context.Context, tenantID, sessionID, reason string, now time.Time) error {
	return s.exec(ctx, `UPDATE `+s.table("support_sessions")+`
		SET escalated_at = coalesce(escalated_at, $1) WHERE tenant_id = $2 AND id = $3`,
		now, tenantID, sessionID)
}
