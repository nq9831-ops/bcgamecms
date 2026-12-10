package support

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

type botQueryRequest struct {
	Kind  string `json:"kind"`
	RefID string `json:"ref_id"`
}

func (u *UserService) handleBotQuery(w http.ResponseWriter, r *http.Request) {
	identity, ok := requireIdentity(w, r)
	if !ok {
		return
	}
	var req botQueryRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	result, err := u.BotQuery(r.Context(), identity.TenantID, identity.UserID, req.Kind, req.RefID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

type botHandoffRequest struct {
	SkillGroup string `json:"skill_group"`
	Context    string `json:"context"`
}

func (u *UserService) handleBotHandoff(w http.ResponseWriter, r *http.Request) {
	identity, ok := requireIdentity(w, r)
	if !ok {
		return
	}
	var req botHandoffRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	handoff, err := u.TransferToHuman(r.Context(), identity.TenantID, identity.UserID, req.SkillGroup, req.Context)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, handoff)
}

// BotQuery only accepts read-only kinds and never accepts a target user from
// the request body; the injected provider enforces tenant/user ownership.
func (u *UserService) BotQuery(ctx context.Context, tenantID, userID, kind, refID string) (BotQueryResult, error) {
	var result BotQueryResult
	if u.botData == nil {
		return result, ErrForbidden
	}
	result.Kind = kind
	switch kind {
	case "balance":
		minor, currency, err := u.botData.GetBalance(ctx, tenantID, userID)
		if err != nil {
			return result, err
		}
		result.Minor, result.Currency = minor, currency
	case "order":
		status, err := u.botData.GetOrderStatus(ctx, tenantID, userID, strings.TrimSpace(refID))
		if err != nil {
			return result, err
		}
		result.Status = status
	case "bet":
		status, err := u.botData.GetBetStatus(ctx, tenantID, userID, strings.TrimSpace(refID))
		if err != nil {
			return result, err
		}
		result.Status = status
	default:
		return result, ErrInvalidInput
	}
	if err := u.recordAccess(ctx, tenantID, userID, "bot_query", kind, refID, nil); err != nil {
		slog.Error("support W61: record bot query failed", "error", err)
	}
	return result, nil
}

// TransferToHuman carries the bot context into a live agent handoff, or into
// a message ticket when no agent is available.
func (u *UserService) TransferToHuman(ctx context.Context, tenantID, userID, skillGroup, contextText string) (BotHandoff, error) {
	var handoff BotHandoff
	contextText = strings.TrimSpace(contextText)
	if contextText == "" || len(contextText) > 10000 {
		return handoff, ErrInvalidInput
	}
	if u.agents != nil {
		agentID, ok, err := u.agents.Available(ctx, tenantID, skillGroup)
		if err != nil {
			return handoff, err
		}
		if ok && agentID != "" {
			handoff.AgentID = agentID
			if err := u.recordAccess(ctx, tenantID, userID, "bot_handoff", "agent", agentID, map[string]any{"context": contextText}); err != nil {
				slog.Error("support W61: record handoff failed", "error", err)
			}
			return handoff, nil
		}
	}
	detail, err := u.CreateTicket(ctx, tenantID, userID, TicketInput{
		Type: "other", Priority: PriorityP1, Subject: "Bot handoff",
		Description: "bot context: " + contextText, SkillGroup: skillGroup,
	})
	if err != nil {
		return handoff, err
	}
	handoff.TicketID = detail.ID
	return handoff, nil
}

func MaskPhone(phone string) string {
	runes := []rune(strings.TrimSpace(phone))
	if len(runes) <= 3 {
		return "***"
	}
	if len(runes) < 7 {
		return string(runes[:3]) + "****"
	}
	return string(runes[:3]) + "****" + string(runes[len(runes)-4:])
}

func MaskEmail(email string) string {
	email = strings.TrimSpace(email)
	idx := strings.Index(email, "@")
	if idx <= 0 {
		return "***"
	}
	local := []rune(email[:idx])
	masked := "***"
	if len(local) > 3 {
		masked = string(local[:3]) + "***"
	}
	return masked + email[idx:]
}

// ReadFullDocument enforces both permission and OTP before exposing an
// unmasked identity document. Denials are audited as well as successes.
func (u *UserService) ReadFullDocument(ctx context.Context, tenantID, actorID, documentID, otp string) (string, error) {
	deny := func(reason string) (string, error) {
		if err := u.recordAccess(ctx, tenantID, actorID, "full_document_read", "document", documentID,
			map[string]any{"result": "denied", "reason": reason}); err != nil {
			slog.Error("support W61: record denied document read failed", "error", err)
		}
		return "", ErrForbidden
	}
	if u.perm == nil || !u.perm.HasPermission(ctx, actorID, PermissionKYCFull) {
		return deny("missing_permission")
	}
	if u.otp == nil || !u.otp.VerifyOTP(ctx, actorID, otp) {
		return deny("invalid_otp")
	}
	if u.docReader == nil {
		return deny("no_reader")
	}
	doc, err := u.docReader.ReadFullDocument(ctx, tenantID, documentID)
	if err != nil {
		return "", err
	}
	if err := u.recordAccess(ctx, tenantID, actorID, "full_document_read", "document", documentID,
		map[string]any{"result": "allowed"}); err != nil {
		slog.Error("support W61: record document read failed", "error", err)
	}
	return doc, nil
}

type BatchRateLimiter struct {
	mu      sync.Mutex
	limit   int
	window  time.Duration
	windows map[string]rateWindow
}

type rateWindow struct {
	start time.Time
	count int
}

func NewBatchRateLimiter(limit int, window time.Duration) *BatchRateLimiter {
	if limit <= 0 {
		limit = 1
	}
	if window <= 0 {
		window = time.Minute
	}
	return &BatchRateLimiter{limit: limit, window: window, windows: make(map[string]rateWindow)}
}

func (l *BatchRateLimiter) Allow(actorID string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	window, ok := l.windows[actorID]
	if !ok || now.Sub(window.start) >= l.window {
		window = rateWindow{start: now, count: 0}
	}
	window.count++
	l.windows[actorID] = window
	return window.count <= l.limit
}

// RecordExport leaves an audit trail and raises an alert for abnormal volume.
func (u *UserService) RecordExport(ctx context.Context, tenantID, actorID string, rows int) error {
	abnormal := rows > u.config.ExportAlertRows
	detail := map[string]any{"rows": rows, "abnormal": abnormal}
	if err := u.recordAccess(ctx, tenantID, actorID, "ticket_export", "tickets", tenantID, detail); err != nil {
		return err
	}
	if !abnormal {
		return nil
	}
	return u.notify(ctx, "abnormal_export", tenantID, "", actorID, "abnormal export volume", detail)
}
