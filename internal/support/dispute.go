package support

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"

	"bcgame/internal/approval"
	"bcgame/internal/notify"
)

// disputePool is the narrow, read/write SQL surface needed by the dispute
// service. pgxpool.Pool satisfies it; cross-domain packages are injected as
// interfaces instead of being imported.
type disputePool interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

// DisputeStore implements CS-030~036. It owns its schema-qualified tables and
// never touches a ledger table directly.
type DisputeStore struct {
	pool   disputePool
	schema string
	deps   DisputeDeps
}

func NewDisputeStore(pool *pgxpool.Pool, schema string, deps DisputeDeps) (*DisputeStore, error) {
	if pool == nil {
		return nil, errors.New("support: nil pool")
	}
	if !validSchemaIdentifier(schema) {
		return nil, fmt.Errorf("support: invalid schema identifier %q", schema)
	}
	if deps.WindowDays <= 0 {
		deps.WindowDays = DefaultDisputeWindowDays
	}
	return &DisputeStore{pool: pool, schema: schema, deps: deps}, nil
}

func (d *DisputeStore) table(name string) string {
	return pgx.Identifier{d.schema, name}.Sanitize()
}

func validSchemaIdentifier(schema string) bool {
	return len(schema) > 0 && len(schema) <= 63 && identifierRE.MatchString(schema)
}

const disputeColumns = `id, tenant_id, ticket_id, user_id, category, subject, description,
 related_id, incident_at, amount_minor, currency, status, decision, decision_reason,
 approval_id, escalation_reason, created_by, created_at, updated_at, resolved_at`

func scanDispute(row rowScanner) (Dispute, error) {
	var item Dispute
	var decision, reason, approvalID, escalation *string
	err := row.Scan(&item.ID, &item.TenantID, &item.TicketID, &item.UserID, &item.Category,
		&item.Subject, &item.Description, &item.RelatedID, &item.IncidentAt, &item.AmountMinor,
		&item.Currency, &item.Status, &decision, &reason, &approvalID,
		&escalation, &item.CreatedBy, &item.CreatedAt, &item.UpdatedAt, &item.ResolvedAt)
	item.Decision, item.DecisionReason = stringValue(decision), stringValue(reason)
	item.ApprovalID, item.EscalationReason = stringValue(approvalID), stringValue(escalation)
	return item, err
}

func (d *DisputeStore) get(ctx context.Context, tenantID, disputeID string) (Dispute, error) {
	item, err := scanDispute(d.pool.QueryRow(ctx, `SELECT `+disputeColumns+` FROM `+d.table("cs_disputes")+
		` WHERE id=$1 AND tenant_id=$2`, disputeID, tenantID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Dispute{}, ErrDisputeNotFound
	}
	return item, err
}

// Accept enforces cs.dispute.window_days=30 on the incident time. An
// out-of-window claim is rejected server-side with the policy explanation.
func (d *DisputeStore) Accept(ctx context.Context, req DisputeAcceptRequest) (Dispute, error) {
	if err := validateFieldLengths([]fieldLimit{
		{"tenant_id", req.TenantID, 128}, {"user_id", req.UserID, 128},
		{"subject", req.Subject, 200}, {"description", req.Description, 10000},
		{"related_id", req.RelatedID, 128}, {"currency", req.Currency, 8},
		{"created_by", req.CreatedBy, 128},
	}); err != nil {
		return Dispute{}, fmt.Errorf("%w: %v", ErrDisputeInvalid, err)
	}
	if req.TenantID == "" || req.UserID == "" || req.Subject == "" || req.Description == "" || req.CreatedBy == "" {
		return Dispute{}, fmt.Errorf("%w: required fields missing", ErrDisputeInvalid)
	}
	if req.Category != DisputeBet && req.Category != DisputeFund && req.Category != DisputePromo {
		return Dispute{}, fmt.Errorf("%w: category must be bet, fund or promo", ErrDisputeInvalid)
	}
	if req.AmountMinor < 0 {
		return Dispute{}, fmt.Errorf("%w: amount_minor must not be negative", ErrDisputeInvalid)
	}
	incidentAt := time.Now().UTC()
	if req.IncidentAt != nil {
		incidentAt = req.IncidentAt.UTC()
	}
	window := time.Duration(d.deps.WindowDays) * 24 * time.Hour
	if incidentAt.Before(time.Now().UTC().Add(-window)) {
		return Dispute{}, fmt.Errorf("%w: 超过 %d 天受理时限，政策不允许超窗受理", ErrDisputeOutOfWindow, d.deps.WindowDays)
	}
	if incidentAt.After(time.Now().UTC().Add(time.Hour)) {
		return Dispute{}, fmt.Errorf("%w: incident_at cannot be in the future", ErrDisputeInvalid)
	}
	id, ticketID := ulid.Make().String(), "T"+ulid.Make().String()
	now := time.Now().UTC()
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Dispute{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO `+d.table("tickets")+`
		(id, ticket_no, tenant_id, user_id, type, status, priority, subject, description,
		 related_type, related_id, updated_at)
		VALUES ($1,$2,$3,$4,'complaint',2,2,$5,$6,'dispute',$7,$8)`,
		ticketID, "T"+ulid.Make().String(), req.TenantID, req.UserID, req.Subject,
		req.Description, id, now); err != nil {
		return Dispute{}, fmt.Errorf("support: create dispute ticket: %w", err)
	}
	item, err := scanDispute(tx.QueryRow(ctx, `INSERT INTO `+d.table("cs_disputes")+`
		(`+disputeColumns+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,NULL,NULL,NULL,NULL,$13,$14,$14,NULL)
		RETURNING `+disputeColumns,
		id, req.TenantID, ticketID, req.UserID, req.Category, req.Subject, req.Description,
		req.RelatedID, incidentAt, req.AmountMinor, req.Currency, DisputeStatusReceived,
		req.CreatedBy, now))
	if err != nil {
		return Dispute{}, fmt.Errorf("support: insert dispute: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO `+d.table("cs_dispute_events")+`
		(tenant_id, dispute_id, event_type, actor_id, note)
		VALUES ($1,$2,'dispute_accepted',$3,$4)`,
		req.TenantID, id, req.CreatedBy, req.Subject); err != nil {
		return Dispute{}, fmt.Errorf("support: record acceptance: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Dispute{}, err
	}
	return item, nil
}

// Decide records the ruling in the ticket and opens a W0 approval for every
// money-affecting outcome. CS itself never mutates a balance.
func (d *DisputeStore) Decide(ctx context.Context, req DisputeDecisionRequest) (Dispute, error) {
	if req.TenantID == "" || req.DisputeID == "" || req.Actor == "" {
		return Dispute{}, fmt.Errorf("%w: tenant, dispute and actor are required", ErrDisputeInvalid)
	}
	if req.Decision != DecisionRefund && req.Decision != DecisionSupplement && req.Decision != DecisionReject {
		return Dispute{}, fmt.Errorf("%w: unknown decision", ErrDisputeInvalid)
	}
	if strings.TrimSpace(req.Reason) == "" {
		return Dispute{}, fmt.Errorf("%w: decision reason is required", ErrDisputeInvalid)
	}
	dispute, err := d.get(ctx, req.TenantID, req.DisputeID)
	if err != nil {
		return Dispute{}, err
	}
	if dispute.Status == DisputeStatusEscalated {
		return Dispute{}, fmt.Errorf("%w: escalated dispute must be decided by compliance", ErrDisputeInvalid)
	}
	if d.deps.Approvals == nil {
		return Dispute{}, ErrApprovalRequired
	}
	approvalRecord, err := d.deps.Approvals.Request(ctx, RefundApprovalRequest{
		TenantID:    req.TenantID,
		FlowCode:    DisputeFlowCode,
		DisputeID:   dispute.ID,
		TicketID:    dispute.TicketID,
		UserID:      dispute.UserID,
		Decision:    req.Decision,
		AmountMinor: dispute.AmountMinor,
		Currency:    dispute.Currency,
		Reason:      req.Reason,
		RequestedBy: req.Actor,
	})
	if err != nil {
		return Dispute{}, err
	}
	if approvalRecord.ID == "" {
		return Dispute{}, ErrApprovalRequired
	}
	now := time.Now().UTC()
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Dispute{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	updated, err := scanDispute(tx.QueryRow(ctx, `UPDATE `+d.table("cs_disputes")+`
		SET status=$1, decision=$2, decision_reason=$3, approval_id=$4, resolved_at=$5, updated_at=$5
		WHERE id=$6 AND tenant_id=$7 RETURNING `+disputeColumns,
		DisputeStatusDecided, req.Decision, req.Reason, approvalRecord.ID, now, dispute.ID, req.TenantID))
	if err != nil {
		return Dispute{}, fmt.Errorf("support: record decision: %w", err)
	}
	body := fmt.Sprintf("裁决: %s; 依据: %s; 审批单: %s（由 BOB/withdraw 执行）", req.Decision, req.Reason, approvalRecord.ID)
	if _, err := tx.Exec(ctx, `INSERT INTO `+d.table("ticket_messages")+`
		(ticket_id, sender_type, sender_id, body, is_internal) VALUES ($1,2,$2,$3,true)`,
		dispute.TicketID, req.Actor, body); err != nil {
		return Dispute{}, fmt.Errorf("support: write decision to ticket: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO `+d.table("ticket_events")+`
		(tenant_id, ticket_id, event_type, actor_type, actor_id, visibility, content)
		VALUES ($1,$2,'dispute_decision',2,$3,1,$4)`,
		req.TenantID, dispute.TicketID, req.Actor, body); err != nil {
		return Dispute{}, fmt.Errorf("support: record decision event: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE `+d.table("tickets")+` SET status=3, updated_at=$1 WHERE id=$2 AND tenant_id=$3`,
		now, dispute.TicketID, req.TenantID); err != nil {
		return Dispute{}, fmt.Errorf("support: resolve ticket: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO `+d.table("cs_dispute_events")+`
		(tenant_id, dispute_id, event_type, actor_id, note) VALUES ($1,$2,$3,$4,$5)`,
		req.TenantID, dispute.ID, "dispute_decided", req.Actor, body); err != nil {
		return Dispute{}, fmt.Errorf("support: record dispute decision event: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Dispute{}, err
	}
	return updated, nil
}

// Escalate writes an ESCALATED ticket event with the reason. No approval or
// ledger entry is created for a case that cannot be judged.
func (d *DisputeStore) Escalate(ctx context.Context, tenantID, disputeID, reason, actor string) (Dispute, error) {
	if strings.TrimSpace(reason) == "" {
		return Dispute{}, fmt.Errorf("%w: escalation reason is required", ErrDisputeInvalid)
	}
	dispute, err := d.get(ctx, tenantID, disputeID)
	if err != nil {
		return Dispute{}, err
	}
	now := time.Now().UTC()
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Dispute{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	updated, err := scanDispute(tx.QueryRow(ctx, `UPDATE `+d.table("cs_disputes")+`
		SET status=$1, escalation_reason=$2, updated_at=$3
		WHERE id=$4 AND tenant_id=$5 RETURNING `+disputeColumns,
		DisputeStatusEscalated, reason, now, disputeID, tenantID))
	if err != nil {
		return Dispute{}, fmt.Errorf("support: escalate dispute: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO `+d.table("ticket_events")+`
		(tenant_id, ticket_id, event_type, actor_type, actor_id, visibility, content)
		VALUES ($1,$2,'dispute_escalate',2,$3,1,$4)`,
		tenantID, dispute.TicketID, actor, reason); err != nil {
		return Dispute{}, fmt.Errorf("support: record escalation: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE `+d.table("tickets")+` SET status=7, updated_at=$1 WHERE id=$2 AND tenant_id=$3`,
		now, dispute.TicketID, tenantID); err != nil {
		return Dispute{}, fmt.Errorf("support: escalate ticket: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO `+d.table("cs_dispute_events")+`
		(tenant_id, dispute_id, event_type, actor_id, note) VALUES ($1,$2,'dispute_escalated',$3,$4)`,
		tenantID, disputeID, actor, reason); err != nil {
		return Dispute{}, fmt.Errorf("support: record dispute escalation: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Dispute{}, err
	}
	return updated, nil
}

// executeByID records the hand-off only. It refuses any request carrying a
// ledger mutation field (decodeJSON rejects unknown fields) and requires an
// approved W0 approval. Actual money movement belongs to BOB/withdraw; the
// approval id is matched against the dispute's stored approval and its status
// is checked through the injected W0 adapter.
func (d *DisputeStore) executeByID(ctx context.Context, tenantID, disputeID string, req DisputeExecutionRequest) (Dispute, error) {
	dispute, err := d.get(ctx, tenantID, disputeID)
	if err != nil {
		return Dispute{}, err
	}
	if dispute.ApprovalID == "" || dispute.ApprovalID != req.ApprovalID {
		return Dispute{}, ErrApprovalRequired
	}
	if d.deps.Approvals == nil {
		return Dispute{}, ErrApprovalRequired
	}
	record, err := d.deps.Approvals.Status(ctx, req.ApprovalID)
	if err != nil {
		return Dispute{}, err
	}
	if record.Status != ApprovalStatusApproved {
		return Dispute{}, ErrApprovalRequired
	}
	meta, _ := json.Marshal(map[string]string{"approval_id": req.ApprovalID, "flow_code": DisputeFlowCode})
	if _, err := d.pool.Exec(ctx, `INSERT INTO `+d.table("cs_dispute_events")+`
		(tenant_id, dispute_id, event_type, actor_id, note, meta)
		VALUES ($1,$2,'approval_handoff',$3,$4,$5::jsonb) ON CONFLICT DO NOTHING`,
		tenantID, disputeID, req.Actor, "客服零账本注入；执行由 BOB/withdraw 完成", string(meta)); err != nil {
		return Dispute{}, fmt.Errorf("support: record approval handoff: %w", err)
	}
	return dispute, nil
}

// NotifyResult sends result, basis and appeal entry. A primary failure falls
// back to the injected InAppSender; without one the notification degrades
// silently and never blocks the decision.
func (d *DisputeStore) NotifyResult(ctx context.Context, tenantID, disputeID string) error {
	dispute, err := d.get(ctx, tenantID, disputeID)
	if err != nil {
		return err
	}
	msg := notify.Message{
		TenantID:     tenantID,
		UserID:       dispute.UserID,
		EventID:      ulid.Make().String(),
		EventKey:     disputeID,
		Topic:        "cs.dispute.result",
		TemplateCode: "cs_dispute_result",
		Locale:       "zh-CN",
		Subject:      "争议处理结果",
		Body: fmt.Sprintf("裁决: %s; 依据: %s。如需申诉，请在结果告知后 7 天内通过申诉入口提交一次复核。",
			dispute.Decision, dispute.DecisionReason),
		Payload: map[string]any{"dispute_id": disputeID, "appeal_entry": "/v1/me/disputes/" + disputeID + "/appeals"},
	}
	channel := "primary"
	if d.deps.Notifier != nil {
		if err := d.deps.Notifier.Send(ctx, msg); err != nil {
			channel = "fallback"
			if d.deps.InApp == nil {
				channel = "fallback_skipped"
			} else if ferr := d.deps.InApp.Send(ctx, msg); ferr != nil {
				return fmt.Errorf("support: in-app fallback failed: %w", ferr)
			}
		}
	} else if d.deps.InApp != nil {
		channel = "fallback"
		if err := d.deps.InApp.Send(ctx, msg); err != nil {
			return fmt.Errorf("support: in-app fallback failed: %w", err)
		}
	} else {
		channel = "skipped"
	}
	meta, _ := json.Marshal(map[string]string{"channel": channel})
	if _, err := d.pool.Exec(ctx, `INSERT INTO `+d.table("cs_dispute_events")+`
		(tenant_id, dispute_id, event_type, actor_id, note, meta)
		VALUES ($1,$2,'dispute_notified','system',$3,$4::jsonb)`,
		tenantID, disputeID, "争议结果已告知", string(meta)); err != nil {
		return fmt.Errorf("support: record notification: %w", err)
	}
	return nil
}

// Stats returns aggregate rates for W63/W64; it writes no report table.
func (d *DisputeStore) Stats(ctx context.Context, tenantID string, from, to time.Time) (DisputeStats, error) {
	stats := DisputeStats{TenantID: tenantID, From: from.UTC(), To: to.UTC()}
	var avg *float64
	err := d.pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM `+d.table("tickets")+` WHERE tenant_id=$1 AND created_at BETWEEN $2 AND $3),
		count(*),
		count(*) FILTER (WHERE decision IS NOT NULL),
		count(*) FILTER (WHERE decision IN ('refund','supplement')),
		avg(extract(epoch FROM (resolved_at - created_at))/3600) FILTER (WHERE resolved_at IS NOT NULL)
		FROM `+d.table("cs_disputes")+` WHERE tenant_id=$1 AND created_at BETWEEN $2 AND $3`,
		tenantID, stats.From, stats.To).Scan(&stats.TotalTickets, &stats.TotalDisputes,
		&stats.Decided, &stats.Won, &avg)
	if err != nil {
		return DisputeStats{}, fmt.Errorf("support: dispute stats: %w", err)
	}
	if stats.TotalTickets > 0 {
		stats.DisputeRate = float64(stats.TotalDisputes) / float64(stats.TotalTickets)
	}
	if stats.Decided > 0 {
		stats.WinRate = float64(stats.Won) / float64(stats.Decided)
	}
	if avg != nil {
		stats.AvgHandlingHours = *avg
	}
	return stats, nil
}

// RegisterDisputeRoutes mounts the dispute endpoints. Route/auth mapping is
// applied by the composition layer (cs.dispute / cs.supervise).
func (d *DisputeStore) RegisterDisputeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/admin/disputes", d.handleAccept)
	mux.HandleFunc("GET /v1/admin/disputes/stats", d.handleStats)
	mux.HandleFunc("GET /v1/admin/disputes/{id}", d.handleGet)
	mux.HandleFunc("POST /v1/admin/disputes/{id}/evidence", d.handleEvidence)
	mux.HandleFunc("POST /v1/admin/disputes/{id}/decision", d.handleDecision)
	mux.HandleFunc("POST /v1/admin/disputes/{id}/escalate", d.handleEscalate)
	mux.HandleFunc("POST /v1/admin/disputes/{id}/execute", d.handleExecute)
	mux.HandleFunc("POST /v1/admin/disputes/{id}/notify", d.handleNotify)
	mux.HandleFunc("POST /v1/admin/disputes/{id}/appeals", d.handleAppeal)
	mux.HandleFunc("POST /v1/admin/disputes/{id}/appeals/{appeal_id}/review", d.handleAppealReview)
}

func (d *DisputeStore) handleAccept(w http.ResponseWriter, r *http.Request) {
	var req DisputeAcceptRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	item, err := d.Accept(r.Context(), req)
	if err != nil {
		writeDisputeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, item)
}

func (d *DisputeStore) handleGet(w http.ResponseWriter, r *http.Request) {
	tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	item, err := d.get(r.Context(), tenantID, r.PathValue("id"))
	if err != nil {
		writeDisputeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (d *DisputeStore) handleEvidence(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TenantID string `json:"tenant_id"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	chain, err := d.CollectEvidence(r.Context(), req.TenantID, r.PathValue("id"))
	if err != nil {
		writeDisputeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, chain)
}

func (d *DisputeStore) handleDecision(w http.ResponseWriter, r *http.Request) {
	var req DisputeDecisionRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	req.DisputeID = r.PathValue("id")
	item, err := d.Decide(r.Context(), req)
	if err != nil {
		writeDisputeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (d *DisputeStore) handleEscalate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TenantID string `json:"tenant_id"`
		Reason   string `json:"reason"`
		Actor    string `json:"actor"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	item, err := d.Escalate(r.Context(), req.TenantID, r.PathValue("id"), req.Reason, req.Actor)
	if err != nil {
		writeDisputeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (d *DisputeStore) handleExecute(w http.ResponseWriter, r *http.Request) {
	var req DisputeExecutionRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	item, err := d.executeByID(r.Context(), req.TenantID, r.PathValue("id"), req)
	if err != nil {
		writeDisputeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (d *DisputeStore) handleNotify(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TenantID string `json:"tenant_id"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if err := d.NotifyResult(r.Context(), req.TenantID, r.PathValue("id")); err != nil {
		writeDisputeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "notified"})
}

func (d *DisputeStore) handleStats(w http.ResponseWriter, r *http.Request) {
	tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	to := time.Now().UTC()
	from := to.Add(-30 * 24 * time.Hour)
	if raw := r.URL.Query().Get("from"); raw != "" {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "invalid from")
			return
		}
		from = parsed.UTC()
	}
	if raw := r.URL.Query().Get("to"); raw != "" {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "invalid to")
			return
		}
		to = parsed.UTC()
	}
	stats, err := d.Stats(r.Context(), tenantID, from, to)
	if err != nil {
		writeDisputeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func writeDisputeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrDisputeNotFound), errors.Is(err, ErrAppealNotFound):
		writeError(w, http.StatusNotFound, "not_found", "dispute resource not found")
	case errors.Is(err, ErrDisputeOutOfWindow):
		writeError(w, http.StatusUnprocessableEntity, "CS_DISPUTE_OUT_OF_WINDOW", err.Error())
	case errors.Is(err, ErrApprovalRequired):
		writeError(w, http.StatusConflict, "CS_APPROVAL_REQUIRED", "approved cs.dispute_refund required")
	case errors.Is(err, ErrSecondAppeal), errors.Is(err, ErrAppealAlreadyReviewed):
		writeError(w, http.StatusConflict, "CS_APPEAL_CLOSED", err.Error())
	case errors.Is(err, ErrDisputeInvalid), errors.Is(err, ErrAppealReviewer), errors.Is(err, ErrAppealNoteRequired):
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "internal_error", "dispute operation failed")
	}
}

// ---- A6: approval Notifier + AuditSink -------------------------------------

type notifySender = notify.Sender

// AuditMetadata carries the IP/UA/trace fields that approval.AuditEvent does
// not expose. Composition injects them from the HTTP request context.
type AuditMetadata struct {
	IP        string
	UserAgent string
	TraceID   string
}

type auditMetadataKey struct{}

func WithAuditMetadata(ctx context.Context, md AuditMetadata) context.Context {
	return context.WithValue(ctx, auditMetadataKey{}, md)
}

// ApprovalAuditSink persists approval lifecycle events into admin_audit_logs
// and optionally fans out an in-app message through notify.InAppSender.
type ApprovalAuditSink struct {
	pool     disputePool
	table    string
	notifier notify.Sender
}

func (a *ApprovalAuditSink) Record(ctx context.Context, e approval.AuditEvent) error {
	md, _ := ctx.Value(auditMetadataKey{}).(AuditMetadata)
	params, _ := json.Marshal(map[string]any{
		"tenant_id": e.TenantID, "actor_role": e.ActorRole, "action": e.Action,
		"object_type": e.ObjectType, "object_id": e.ObjectID,
		"reason_code": e.ReasonCode, "note": e.Note,
		"before": e.Before, "after": e.After, "trace_id": md.TraceID,
	})
	path := fmt.Sprintf("/approvals/%s/%s", e.ObjectType, e.ObjectID)
	if _, err := a.pool.Exec(ctx, `INSERT INTO `+a.table+`
		(actor, method, path, params_summary, status_code, ip, user_agent)
		VALUES ($1,'APPROVAL',$2,$3::jsonb,200,$4,$5)`,
		e.ActorID, path, string(params), nullableString(md.IP), nullableString(md.UserAgent)); err != nil {
		return fmt.Errorf("support: approval audit: %w", err)
	}
	if a.notifier != nil {
		// Notification is best-effort: a delivery failure must not erase or
		// roll back the audit record.
		_ = a.notifier.Send(ctx, notify.Message{
			TenantID: e.TenantID, UserID: e.ActorID, EventID: ulid.Make().String(),
			EventKey: e.ObjectID, Topic: "approval.audit", TemplateCode: "approval_audit",
			Locale: "zh-CN", Subject: "审批操作留痕", Body: e.Action,
		})
	}
	return nil
}

// ApprovalNotifier implements approval.Notifier on top of notify.Sender.
type ApprovalNotifier struct{ sender notify.Sender }

func NewApprovalNotifier(sender notify.Sender) *ApprovalNotifier {
	return &ApprovalNotifier{sender: sender}
}

func (n *ApprovalNotifier) Notify(ctx context.Context, tenantID, userID, topic, subject, body string) error {
	if n.sender == nil {
		return nil
	}
	return n.sender.Send(ctx, notify.Message{
		TenantID: tenantID, UserID: userID, EventID: ulid.Make().String(),
		EventKey: topic, Topic: topic, TemplateCode: "approval_notice",
		Locale: "zh-CN", Subject: subject, Body: body,
	})
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}
