package support

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"

	"bcgame/internal/approval"
	"bcgame/internal/notify"
)

const disputeTestDSN = "postgres://postgres@127.0.0.1:54329/bcgame_w62?sslmode=disable"

type approvalFake struct {
	record    ApprovalRecord
	requests  []RefundApprovalRequest
	statusErr error
}

func (f *approvalFake) Request(_ context.Context, req RefundApprovalRequest) (ApprovalRecord, error) {
	f.requests = append(f.requests, req)
	return f.record, nil
}

func (f *approvalFake) Status(context.Context, string) (ApprovalRecord, error) {
	return f.record, f.statusErr
}

type failingSender struct{}

func (failingSender) Send(context.Context, notify.Message) error { return errors.New("provider down") }

func disputeTestDSNValue() string {
	if dsn := os.Getenv("TEST_DATABASE_URL"); dsn != "" {
		return dsn
	}
	return disputeTestDSN
}

func applyMigration(t *testing.T, pool *pgxpool.Pool, path string) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if _, err := pool.Exec(context.Background(), string(body)); err != nil {
		t.Fatalf("apply %s: %v", path, err)
	}
}

func setupDisputeEnv(t *testing.T, deps DisputeDeps) (*DisputeStore, *pgxpool.Pool, string) {
	t.Helper()
	ctx := context.Background()
	schema := fmt.Sprintf("w62d_%s", strings.ToLower(ulid.Make().String()))
	cfg, err := pgxpool.ParseConfig(disputeTestDSNValue())
	if err != nil {
		t.Fatalf("parse DSN: %v", err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatalf("ping: %v", err)
	}
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		pool.Close()
		t.Fatalf("reset schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
		pool.Close()
	})
	for _, path := range []string{
		"../../db/support/migrations/001_tickets.sql",
		"../../db/support/migrations/002_cs_schema.sql",
		"../../db/support/migrations/005_cs_dispute.sql",
	} {
		applyMigration(t, pool, path)
	}
	if deps.Approvals == nil {
		deps.Approvals = &approvalFake{record: ApprovalRecord{ID: "apr-default", Status: ApprovalStatusPending}}
	}
	store, err := NewDisputeStore(pool, schema, deps)
	if err != nil {
		t.Fatalf("NewDisputeStore: %v", err)
	}
	return store, pool, schema
}

func acceptance(category string, incidentAt time.Time) DisputeAcceptRequest {
	return DisputeAcceptRequest{
		TenantID:    "t1",
		UserID:      "u1",
		Category:    category,
		Subject:     "注单争议",
		Description: "派彩与预期不符",
		RelatedID:   "bet-1",
		IncidentAt:  &incidentAt,
		AmountMinor: 1000,
		Currency:    "CNY",
		CreatedBy:   "agent-1",
	}
}

func TestAcceptRejectsOutOfWindowDispute(t *testing.T) {
	store, _, _ := setupDisputeEnv(t, DisputeDeps{})
	_, err := store.Accept(context.Background(), acceptance("bet", time.Now().Add(-31*24*time.Hour)))
	if !errors.Is(err, ErrDisputeOutOfWindow) {
		t.Fatalf("expected out-of-window rejection, got %v", err)
	}
}

func TestAcceptDecisionWritesTicketAndRequestsApproval(t *testing.T) {
	approvals := &approvalFake{record: ApprovalRecord{ID: "apr-1", Status: 1}}
	store, pool, _ := setupDisputeEnv(t, DisputeDeps{Approvals: approvals})
	ctx := context.Background()
	dispute, err := store.Accept(ctx, acceptance("bet", time.Now().Add(-24*time.Hour)))
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	if dispute.TicketID == "" || dispute.Status != DisputeStatusReceived {
		t.Fatalf("accept must create linked ticket and received status: %+v", dispute)
	}
	decided, err := store.Decide(ctx, DisputeDecisionRequest{
		TenantID: "t1", DisputeID: dispute.ID, Decision: DecisionRefund,
		Reason: "证据支持退款", Actor: "agent-1",
	})
	if err != nil {
		t.Fatalf("decide: %v", err)
	}
	if decided.Status != DisputeStatusDecided || decided.Decision != DecisionRefund || decided.ApprovalID != "apr-1" {
		t.Fatalf("decision not persisted: %+v", decided)
	}
	if len(approvals.requests) != 1 {
		t.Fatalf("expected exactly one approval request, got %d", len(approvals.requests))
	}
	req := approvals.requests[0]
	if req.FlowCode != DisputeFlowCode || req.DisputeID != dispute.ID || req.AmountMinor != 1000 || req.TicketID == "" {
		t.Fatalf("wrong approval request: %+v", req)
	}
	var body string
	if err := pool.QueryRow(ctx, `SELECT body FROM ticket_messages WHERE ticket_id=$1 AND is_internal=true`, dispute.TicketID).Scan(&body); err != nil {
		t.Fatalf("decision must be written to ticket: %v", err)
	}
	if !bytes.Contains([]byte(body), []byte("证据支持退款")) {
		t.Fatalf("ticket decision missing reason: %q", body)
	}
}

func TestExecuteRejectsLedgerMutationAndPendingApproval(t *testing.T) {
	approvals := &approvalFake{record: ApprovalRecord{ID: "apr-1", Status: ApprovalStatusPending}}
	store, _, _ := setupDisputeEnv(t, DisputeDeps{Approvals: approvals})
	ctx := context.Background()
	dispute, err := store.Accept(ctx, acceptance("fund", time.Now()))
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	if _, err := store.Decide(ctx, DisputeDecisionRequest{
		TenantID: "t1", DisputeID: dispute.ID, Decision: DecisionRefund, Reason: "退款", Actor: "agent-1",
	}); err != nil {
		t.Fatalf("decide: %v", err)
	}
	mux := http.NewServeMux()
	store.RegisterDisputeRoutes(mux)
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/admin/disputes/"+dispute.ID+"/execute", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	if rec := post(`{"tenant_id":"t1","approval_id":"apr-1","actor":"a","ledger_entries":[{"amount_minor":-1000}]}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("ledger injection must be rejected server-side, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := post(`{"tenant_id":"t1","actor":"a"}`); rec.Code != http.StatusConflict {
		t.Fatalf("missing approval must be rejected, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := post(`{"tenant_id":"t1","approval_id":"apr-1","actor":"a"}`); rec.Code != http.StatusConflict {
		t.Fatalf("pending approval must not execute, got %d: %s", rec.Code, rec.Body.String())
	}
	if len(approvals.requests) != 1 {
		t.Fatalf("execute must not re-request approval: %d", len(approvals.requests))
	}
	approvals.record.Status = ApprovalStatusApproved
	if rec := post(`{"tenant_id":"t1","approval_id":"apr-1","actor":"a"}`); rec.Code != http.StatusOK {
		t.Fatalf("approved execution should succeed, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestEscalateWritesTicketEvent(t *testing.T) {
	store, pool, _ := setupDisputeEnv(t, DisputeDeps{})
	ctx := context.Background()
	dispute, err := store.Accept(ctx, acceptance("promo", time.Now()))
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	_, err = store.Escalate(ctx, "t1", dispute.ID, "证据矛盾，无法判定", "agent-1")
	if err != nil {
		t.Fatalf("escalate: %v", err)
	}
	var eventType, content string
	if err := pool.QueryRow(ctx, `SELECT event_type, content FROM ticket_events WHERE ticket_id=$1`, dispute.TicketID).Scan(&eventType, &content); err != nil {
		t.Fatalf("escalation event missing: %v", err)
	}
	if eventType != "dispute_escalate" || !bytes.Contains([]byte(content), []byte("证据矛盾")) {
		t.Fatalf("wrong escalation event: %s / %s", eventType, content)
	}
}

func TestNotifyFallsBackAndDoesNotBlock(t *testing.T) {
	fallback := notify.NewMemorySender(notify.ChannelInApp)
	store, _, _ := setupDisputeEnv(t, DisputeDeps{Notifier: failingSender{}, InApp: fallback})
	ctx := context.Background()
	dispute, err := store.Accept(ctx, acceptance("bet", time.Now()))
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	if _, err := store.Decide(ctx, DisputeDecisionRequest{
		TenantID: "t1", DisputeID: dispute.ID, Decision: DecisionReject, Reason: "证据不足", Actor: "agent-1",
	}); err != nil {
		t.Fatalf("decide: %v", err)
	}
	if err := store.NotifyResult(ctx, "t1", dispute.ID); err != nil {
		t.Fatalf("fallback must not block: %v", err)
	}
	sends := fallback.Sends()
	if len(sends) != 1 || !bytes.Contains([]byte(sends[0].Body), []byte("申诉")) {
		t.Fatalf("expected in-app fallback with appeal entry, got %+v", sends)
	}
	plain, _, _ := setupDisputeEnv(t, DisputeDeps{Notifier: failingSender{}})
	d2, err := plain.Accept(ctx, acceptance("bet", time.Now()))
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := plain.NotifyResult(ctx, "t1", d2.ID); err != nil {
		t.Fatalf("missing fallback must degrade silently: %v", err)
	}
}

func TestDisputeStats(t *testing.T) {
	store, _, _ := setupDisputeEnv(t, DisputeDeps{})
	ctx := context.Background()
	for _, decision := range []string{DecisionRefund, DecisionReject} {
		dispute, err := store.Accept(ctx, acceptance("bet", time.Now()))
		if err != nil {
			t.Fatalf("accept: %v", err)
		}
		if _, err := store.Decide(ctx, DisputeDecisionRequest{
			TenantID: "t1", DisputeID: dispute.ID, Decision: decision, Reason: "测试", Actor: "agent-1",
		}); err != nil {
			t.Fatalf("decide: %v", err)
		}
	}
	stats, err := store.Stats(ctx, "t1", time.Now().Add(-24*time.Hour), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats.TotalDisputes != 2 || stats.Decided != 2 || stats.Won != 1 || stats.WinRate != 0.5 {
		t.Fatalf("bad stats: %+v", stats)
	}
	if stats.TotalTickets != 2 || stats.DisputeRate != 1 {
		t.Fatalf("bad dispute rate: %+v", stats)
	}
	if stats.AvgHandlingHours < 0 {
		t.Fatalf("bad average handling time: %+v", stats)
	}
}

func TestApprovalAuditSinkAndNotifier(t *testing.T) {
	_, pool, schema := setupDisputeEnv(t, DisputeDeps{})
	ctx := context.Background()
	applyMigration(t, pool, "../../db/report/migrations/001_admin_audit_logs.sql")
	sender := notify.NewMemorySender(notify.ChannelInApp)
	sink, err := NewApprovalAuditSink(pool, schema, sender)
	if err != nil {
		t.Fatalf("NewApprovalAuditSink: %v", err)
	}
	var _ approval.AuditSink = sink
	mdCtx := WithAuditMetadata(ctx, AuditMetadata{IP: "127.0.0.1", UserAgent: "test", TraceID: "tr-1"})
	if err := sink.Record(mdCtx, approval.AuditEvent{
		TenantID: "t1", ActorID: "admin", Action: "approval.approve",
		ObjectType: "cs.dispute_refund", ObjectID: "apr-1", ReasonCode: "CS_DISPUTE",
	}); err != nil {
		t.Fatalf("record audit: %v", err)
	}
	var actor, method, path, ip, userAgent string
	var params []byte
	if err := pool.QueryRow(ctx, `SELECT actor, method, path, params_summary::text, ip, user_agent FROM admin_audit_logs`).Scan(
		&actor, &method, &path, &params, &ip, &userAgent); err != nil {
		t.Fatalf("audit row missing: %v", err)
	}
	if actor != "admin" || method != "APPROVAL" || path != "/approvals/cs.dispute_refund/apr-1" || ip != "127.0.0.1" || userAgent != "test" {
		t.Fatalf("wrong audit row: %s %s %s %s %s", actor, method, path, ip, userAgent)
	}
	if !bytes.Contains(params, []byte("approval.approve")) || !bytes.Contains(params, []byte("tr-1")) {
		t.Fatalf("audit params missing action/trace: %s", params)
	}
	if len(sender.Sends()) != 1 {
		t.Fatalf("audit sink must fan out optional in-app message: %+v", sender.Sends())
	}
	notifier := NewApprovalNotifier(sender)
	var _ approval.Notifier = notifier
	if err := notifier.Notify(ctx, "t1", "u1", "approval.result", "审批结果", "争议审批通过"); err != nil {
		t.Fatalf("notify: %v", err)
	}
	if len(sender.Sends()) != 2 {
		t.Fatalf("notifier must send one message: %+v", sender.Sends())
	}
	if err := NewApprovalNotifier(nil).Notify(ctx, "t1", "u1", "t", "s", "b"); err != nil {
		t.Fatalf("nil sender must be opt-in no-op: %v", err)
	}
}

func TestDisputeHTTPAcceptAndGet(t *testing.T) {
	store, _, _ := setupDisputeEnv(t, DisputeDeps{})
	mux := http.NewServeMux()
	store.RegisterDisputeRoutes(mux)
	payload, _ := json.Marshal(acceptance("bet", time.Now()))
	req := httptest.NewRequest(http.MethodPost, "/v1/admin/disputes", bytes.NewReader(payload))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("accept HTTP: %d %s", rec.Code, rec.Body.String())
	}
	var created Dispute
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode: %v", err)
	}
	get := httptest.NewRequest(http.MethodGet, "/v1/admin/disputes/"+created.ID+"?tenant_id=t1", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, get)
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(created.ID)) {
		t.Fatalf("get HTTP: %d %s", rec.Code, rec.Body.String())
	}
}
