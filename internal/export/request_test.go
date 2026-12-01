package export

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"bcgame/internal/approval"
)

func newStore(t *testing.T) (*Store, *approval.Store) {
	t.Helper()
	pool, ap, schema := newTestEnv(t)
	s, err := NewStore(pool, Config{
		Schema: schema, ApprovalSchema: schema, MaxRows: 50000, RateLimit: 3,
		LinkTTL: 24 * time.Hour, SigningKey: []byte("test-signing-key-32-bytes-long!!"),
	}, ap)
	if err != nil {
		t.Fatal(err)
	}
	return s, ap
}

func TestRequestRequiresPurpose(t *testing.T) {
	s, _ := newStore(t)
	_, err := s.Request(context.Background(), "t1", "ops1", "", "bets", map[string]any{"from": "2026-12-01"}, 10)
	var v *Violation
	if !errors.As(err, &v) || v.Code != "EXP_PURPOSE_REQUIRED" {
		t.Fatalf("err=%v want EXP_PURPOSE_REQUIRED", err)
	}
}

func TestRequestCreatesApproval(t *testing.T) {
	s, ap := newStore(t)
	ctx := context.Background()
	job, err := s.Request(ctx, "t1", "ops1", "月度对账", "bets", map[string]any{"from": "2026-12-01"}, 100)
	if err != nil || job.ID == "" || job.Status != JobPending {
		t.Fatalf("job=%+v err=%v", job, err)
	}
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM approvals WHERE object_type='export_job' AND object_id=$1 AND status=1`, job.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("approvals=%d want 1", n)
	}
	_ = ap
}

func TestRequestOverMaxRowsRejected(t *testing.T) {
	s, _ := newStore(t)
	_, err := s.Request(context.Background(), "t1", "ops1", "拖库", "bets", map[string]any{}, 50001)
	var v *Violation
	if !errors.As(err, &v) || v.Code != "EXP_SCOPE_TOO_LARGE" {
		t.Fatalf("err=%v want EXP_SCOPE_TOO_LARGE", err)
	}
}

func TestRequestRateLimited(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if _, err := s.Request(ctx, "t1", "ops1", "对账", "bets", map[string]any{"i": i}, 10); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	_, err := s.Request(ctx, "t1", "ops1", "对账", "bets", map[string]any{"i": 99}, 10)
	var v *Violation
	if !errors.As(err, &v) || v.Code != "EXP_RATE_LIMITED" {
		t.Fatalf("err=%v want EXP_RATE_LIMITED", err)
	}
}

// recordingAudit captures the AuditEvent payloads emitted by the approval
// store so the linkage can be asserted on event contents, not event counts.
type recordingAudit struct{ events []approval.AuditEvent }

func (r *recordingAudit) Record(_ context.Context, e approval.AuditEvent) error {
	r.events = append(r.events, e)
	return nil
}

// TestRequestLinksApprovalPayload asserts that Request hands the export job
// identity and its declared scope to the approval centre: the approval row is
// pinned to the export.job flow and its payload carries purpose, object_type
// and estimated_rows verbatim.
func TestRequestLinksApprovalPayload(t *testing.T) {
	pool, _, schema := newTestEnv(t)
	audit := &recordingAudit{}
	ap, err := approval.NewStore(pool, approval.Config{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	ap.SetAuditSink(audit)
	s, err := NewStore(pool, Config{
		Schema: schema, ApprovalSchema: schema, MaxRows: 50000, RateLimit: 3,
		LinkTTL: 24 * time.Hour, SigningKey: []byte("test-signing-key-32-bytes-long!!"),
	}, ap)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	job, err := s.Request(ctx, "t1", "ops1", "月度对账", "bets", map[string]any{"from": "2026-12-01"}, 1234)
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	var flowCode, payloadRaw string
	var version int
	err = pool.QueryRow(ctx, `SELECT flow_code, flow_version, payload::text FROM approvals
		WHERE object_type='export_job' AND object_id=$1`, job.ID).Scan(&flowCode, &version, &payloadRaw)
	if err != nil {
		t.Fatalf("read approval: %v", err)
	}
	if flowCode != "export.job" || version != 1 {
		t.Fatalf("approval flow=%s v%d want export.job v1", flowCode, version)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(payloadRaw), &payload); err != nil {
		t.Fatalf("decode payload %q: %v", payloadRaw, err)
	}
	if payload["purpose"] != "月度对账" || payload["object_type"] != "bets" {
		t.Fatalf("payload=%v want purpose=月度对账 object_type=bets", payload)
	}
	if rows, ok := payload["estimated_rows"].(float64); !ok || int(rows) != 1234 {
		t.Fatalf("payload estimated_rows=%v want 1234", payload["estimated_rows"])
	}

	// The approval centre must audit the linkage on the export job object.
	var start *approval.AuditEvent
	for i := range audit.events {
		if audit.events[i].Action == "approval.start" {
			start = &audit.events[i]
		}
	}
	if start == nil {
		t.Fatalf("audit events=%+v want an approval.start event", audit.events)
	}
	if start.TenantID != "t1" || start.ActorID != "ops1" {
		t.Fatalf("audit tenant/actor=%s/%s want t1/ops1", start.TenantID, start.ActorID)
	}
	if start.ObjectType != "export_job" || start.ObjectID != job.ID {
		t.Fatalf("audit object=%s/%s want export_job/%s", start.ObjectType, start.ObjectID, job.ID)
	}
}

func TestGetReturnsJob(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	created, err := s.Request(ctx, "t1", "ops1", "对账", "bets", map[string]any{"from": "2026-12-01"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, "t1", created.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.ID != created.ID || got.Status != JobPending || got.Purpose != "对账" || got.ObjectType != "bets" || got.RequestedBy != "ops1" {
		t.Fatalf("got=%+v", got)
	}
	if got.CreatedAt.IsZero() {
		t.Fatal("created_at not populated")
	}
	var q map[string]any
	if err := json.Unmarshal(got.Query, &q); err != nil {
		t.Fatalf("query=%s err=%v", got.Query, err)
	}
	if q["from"] != "2026-12-01" {
		t.Fatalf("query=%v want from=2026-12-01", q)
	}
}

func TestGetTenantIsolationAndNotFound(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	job, err := s.Request(ctx, "t1", "ops1", "对账", "bets", map[string]any{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, "t2", job.ID); err == nil {
		t.Fatal("cross-tenant get must not succeed")
	}
	_, err = s.Get(ctx, "t1", "01NOTAREALJOB")
	var v *Violation
	if !errors.As(err, &v) || v.Code != "EXP_NOT_FOUND" || v.HTTPStatus != 404 {
		t.Fatalf("err=%v want EXP_NOT_FOUND 404", err)
	}
}

func TestNewStoreValidatesConfig(t *testing.T) {
	pool, ap, schema := newTestEnv(t)
	cases := []struct {
		name string
		cfg  Config
	}{
		{"schema", Config{Schema: "bad; name", ApprovalSchema: schema, SigningKey: key()}},
		{"approval schema", Config{Schema: schema, ApprovalSchema: "1bad", SigningKey: key()}},
		{"signing key", Config{Schema: schema, ApprovalSchema: schema, SigningKey: []byte("short")}},
	}
	for _, tc := range cases {
		if _, err := NewStore(pool, tc.cfg, ap); err == nil {
			t.Fatalf("%s: want error", tc.name)
		}
	}
	if _, err := NewStore(nil, Config{Schema: schema, ApprovalSchema: schema, SigningKey: key()}, ap); err == nil {
		t.Fatal("nil pool: want error")
	}
	if _, err := NewStore(pool, Config{Schema: schema, ApprovalSchema: schema, SigningKey: key()}, nil); err == nil {
		t.Fatal("nil approval store: want error")
	}
}

func TestNewStoreDefaultsAndApprovalSchemaMismatch(t *testing.T) {
	pool, ap, schema := newTestEnv(t)
	s, err := NewStore(pool, Config{Schema: schema, ApprovalSchema: schema, SigningKey: key()}, ap)
	if err != nil {
		t.Fatalf("defaults: %v", err)
	}
	if s.cfg.MaxRows != 50000 || s.cfg.RateLimit != 10 || s.cfg.LinkTTL != 24*time.Hour {
		t.Fatalf("defaults=%+v want MaxRows=50000 RateLimit=10 LinkTTL=24h", s.cfg)
	}
	if _, err := NewStore(pool, Config{
		Schema: schema, ApprovalSchema: "w0_other", SigningKey: key(),
	}, ap); err == nil {
		t.Fatal("approval schema mismatch: want error")
	}
}

func key() []byte { return []byte("test-signing-key-32-bytes-long!!") }

// TestRequestWithoutApprovalLinkLeavesNoJob asserts the linkage is atomic from
// the caller's view: when the approval centre cannot open the flow, no orphan
// export job survives and the error is propagated.
func TestRequestWithoutApprovalLinkLeavesNoJob(t *testing.T) {
	pool, ap, schema := newTestEnv(t)
	if _, err := pool.Exec(context.Background(), `UPDATE approval_flows SET status=0 WHERE flow_code='export.job'`); err != nil {
		t.Fatal(err)
	}
	s, err := NewStore(pool, Config{
		Schema: schema, ApprovalSchema: schema, MaxRows: 50000, RateLimit: 3,
		LinkTTL: 24 * time.Hour, SigningKey: key(),
	}, ap)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Request(context.Background(), "t1", "ops1", "对账", "bets", map[string]any{}, 10)
	if err == nil {
		t.Fatal("want error when no enabled flow exists")
	}
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM export_jobs WHERE tenant_id='t1'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("orphan export_jobs=%d want 0", n)
	}
}
