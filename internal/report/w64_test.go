package report

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"bcgame/internal/api"
	"bcgame/internal/approval"
	"bcgame/internal/export"
)

const (
	w64DSN       = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
	w64Day       = "2026-12-01"
	w64ReportDSN = "w64_report"
	w64AdminDSN  = "w64_admin"
	w64PIIDSN    = "w64_pii"
	w64Tenant    = "t1"
	w64Currency  = "CNY"
)

type w64Env struct {
	pool     *pgxpool.Pool
	store    *W64Store
	exporter *w64FakeExporter
}

type w64FakeExporter struct {
	calls []w64ExportCall
	job   export.Job
}

type w64ExportCall struct {
	tenant, actor, purpose, object string
	query                          any
	rows                           int
}

func (f *w64FakeExporter) Request(_ context.Context, tenant, actor, purpose, object string, query any, rows int) (export.Job, error) {
	f.calls = append(f.calls, w64ExportCall{tenant, actor, purpose, object, query, rows})
	return f.job, nil
}

func setupW64(t *testing.T) *w64Env {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, w64DSN)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatalf("ping: %v", err)
	}
	for _, schema := range []string{w64ReportDSN, w64AdminDSN, w64PIIDSN} {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q;`, schema, schema)); err != nil {
			t.Fatalf("reset %s: %v", schema, err)
		}
	}
	t.Cleanup(func() {
		for _, schema := range []string{w64ReportDSN, w64AdminDSN, w64PIIDSN} {
			_, _ = pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE;`, schema))
		}
		pool.Close()
	})
	w64Apply(t, pool, w64ReportDSN, "../../db/report/migrations/002_metric_definitions.sql", "../../db/report/migrations/004_report_layering.sql")
	w64Apply(t, pool, w64AdminDSN, "../../db/admin/migrations/001_rbac.sql", "../../db/admin/migrations/006_export_jobs.sql")
	w64Apply(t, pool, w64AdminDSN, "../../db/admin/migrations/008_export_view.sql")
	w64Exec(t, pool, w64PIIDSN, `CREATE TABLE user_pii (tenant_id text NOT NULL, user_id text NOT NULL, phone text, id_no text, PRIMARY KEY (tenant_id, user_id));
		INSERT INTO user_pii VALUES ('t1','u1','13800000001','ID1'),('t1','u2','13800000002','ID2'),('t2','u9','13900000009','ID9');`)
	w64Exec(t, pool, w64ReportDSN, `
		INSERT INTO report_ads_daily_business (tenant_id,day,currency,deposit_minor,withdrawal_minor,stake_minor,payout_minor,ggr_minor,active_users,data_updated_at,version)
		VALUES ('t1',DATE '2026-12-01','CNY',23000,700,10000,4000,6000,2,'2026-12-01T03:00:00Z',7);
		INSERT INTO report_dwd_orders (tenant_id,order_id,kind,user_id,currency,amount_minor,status,occurred_at)
		VALUES ('t1','d1','deposit','u1','CNY',13000,4,'2026-12-01T01:00:00Z'),
		       ('t1','d2','deposit','u2','CNY',10000,4,'2026-12-01T02:00:00Z');
		INSERT INTO report_dwd_bets (tenant_id,bet_id,user_id,game_id,currency,stake_minor,payout_minor,status,placed_at,settled_at)
		VALUES ('t1','b1','u1','g1','CNY',10000,4000,4,'2026-12-01T01:30:00Z','2026-12-01T02:30:00Z');
	`)
	for _, metric := range []struct {
		code, dimension, id string
		value               int64
	}{
		{"deposit_amount", "tenant", "t1", 23000},
		{"withdrawal_amount", "tenant", "t1", 700},
		{"net_deposit", "tenant", "t1", 22300},
		{"stake_amount", "tenant", "t1", 10000},
		{"ggr", "tenant", "t1", 6000},
		{"active_users", "tenant", "t1", 2},
		{"valid_turnover", "tenant", "t1", 9000},
		{"commission_cost", "agent", "L1:CN:a1", 300},
		{"channel_success_rate", "channel", "c1", 950000},
		{"bonus_cost", "campaign", "p1", 500},
		{"risk_hit_rate", "tenant", "t1", 120000},
		{"cs_dispute_rate", "tenant", "t1", 666667},
		{"cs_win_rate", "tenant", "t1", 500000},
		{"cs_handle_hours", "tenant", "t1", 7200},
		{"cs_sla_rate", "tenant", "t1", 900000},
	} {
		w64Exec(t, pool, w64ReportDSN, fmt.Sprintf(`INSERT INTO report_dws_daily
			(tenant_id,day,currency,dimension,dimension_id,metric_code,value)
			VALUES ('t1',DATE '2026-12-01','CNY','%s','%s','%s',%d)`, metric.dimension, metric.id, metric.code, metric.value))
	}
	w64Exec(t, pool, w64AdminDSN, `INSERT INTO export_jobs (id,tenant_id,requested_by,purpose,object_type,query,status)
		VALUES ('j1','t1','ops1','对账','business_daily','{}'::jsonb,4);`)
	w64Exec(t, pool, w64ReportDSN, `INSERT INTO data_quality_checks (tenant_id,job_id,check_type,metric,expected,actual,passed)
		VALUES ('t1','j1','completeness','rows','2','2',true),('t2','j1','completeness','rows','2','1',false);`)
	store, err := NewW64Store(pool, W64Config{
		ReportSchema: w64ReportDSN, AdminSchema: w64AdminDSN, PIISchema: w64PIIDSN,
	})
	if err != nil {
		t.Fatalf("NewW64Store: %v", err)
	}
	fake := &w64FakeExporter{job: export.Job{ID: "j2", TenantID: "t1", Status: export.JobPending}}
	store.SetExporter(fake)
	return &w64Env{pool: pool, store: store, exporter: fake}
}

func w64Apply(t *testing.T, pool *pgxpool.Pool, schema string, paths ...string) {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(w64DSN)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	p, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	for _, path := range paths {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Exec(context.Background(), string(body)); err != nil {
			t.Fatalf("apply %s: %v", path, err)
		}
	}
}

func w64Exec(t *testing.T, pool *pgxpool.Pool, schema, sql string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "SET search_path TO "+pgx.Identifier{schema}.Sanitize()+"; "+sql); err != nil {
		t.Fatalf("seed %s: %v", schema, err)
	}
}

func w64Scope(perms ...string) W64Scope {
	return W64Scope{TenantID: w64Tenant, UserID: "ops1", Permissions: perms}
}

func w64Request(t *testing.T, mux *http.ServeMux, method, target string, scope W64Scope) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	ctx := WithW64Scope(api.WithIdentity(req.Context(), api.Identity{TenantID: scope.TenantID, UserID: scope.UserID}), scope)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

func TestW64NineReportsDefinitionsAndMeta(t *testing.T) {
	env := setupW64(t)
	ctx := context.Background()
	if err := env.store.EnsureDefinitions(ctx, w64Tenant); err != nil {
		t.Fatalf("EnsureDefinitions: %v", err)
	}
	for _, code := range W64ReportCodes {
		got, err := env.store.Report(ctx, w64Scope("reports.view"), code, w64Day, w64Currency, "", "")
		if err != nil {
			t.Fatalf("Report(%s): %v", code, err)
		}
		if got.Code != code || got.Day != w64Day || got.Currency != w64Currency || len(got.Metrics) == 0 {
			t.Fatalf("Report(%s) = %+v", code, got)
		}
		if got.Meta.Version != 7 || got.Meta.DataUpdatedAt.IsZero() || got.Meta.Owner == "" || got.Meta.Delay == "" || got.Meta.Doc == "" {
			t.Fatalf("Report(%s) meta = %+v", code, got.Meta)
		}
	}
	if _, err := env.store.Report(ctx, w64Scope("reports.view"), "unknown", w64Day, w64Currency, "", ""); err == nil {
		t.Fatal("unknown report code must fail")
	}
}

func TestW64ReportScopedByIdentityNotQueryParam(t *testing.T) {
	env := setupW64(t)
	ctx := context.Background()
	if err := env.store.EnsureDefinitions(ctx, w64Tenant); err != nil {
		t.Fatal(err)
	}
	other := W64Scope{TenantID: "t2", UserID: "ops2", Permissions: []string{"reports.view"}}
	if _, err := env.store.Report(ctx, other, "business_daily", w64Day, w64Currency, "", ""); err == nil {
		t.Fatal("cross-tenant report must be denied")
	}
	mux := http.NewServeMux()
	env.store.RegisterReportRoutes(mux)
	// query-param tenant must never override the context identity
	rec := w64Request(t, mux, http.MethodGet, "/v1/admin/reports/business_daily?date=2026-12-01&currency=CNY&tenant_id=t2", w64Scope("reports.view"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got W64Report
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.TenantID != w64Tenant {
		t.Fatalf("tenant=%s want %s", got.TenantID, w64Tenant)
	}
	anon := httptest.NewRecorder()
	anonReq := httptest.NewRequest(http.MethodGet, "/v1/admin/reports/business_daily?date=2026-12-01&currency=CNY", nil)
	mux.ServeHTTP(anon, anonReq)
	if anon.Code != http.StatusUnauthorized {
		t.Fatalf("missing identity status=%d", anon.Code)
	}
	forbidden := w64Request(t, mux, http.MethodGet, "/v1/admin/reports/business_daily?date=2026-12-01&currency=CNY", w64Scope())
	if forbidden.Code != http.StatusForbidden {
		t.Fatalf("missing permission status=%d", forbidden.Code)
	}
}

func TestW64DrilldownMatchesReportAndMasksSensitive(t *testing.T) {
	env := setupW64(t)
	ctx := context.Background()
	if err := env.store.EnsureDefinitions(ctx, w64Tenant); err != nil {
		t.Fatal(err)
	}
	report, err := env.store.Report(ctx, w64Scope("reports.view"), "business_daily", w64Day, w64Currency, "", "")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := env.store.Drilldown(ctx, w64Scope("reports.view"), "business_daily", w64Day, w64Currency, "user", "u1")
	if err != nil {
		t.Fatalf("Drilldown: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("drilldown rows=%d want 2", len(rows))
	}
	var sum int64
	for _, row := range rows {
		sum += row.AmountMinor
		if row.Phone != nil || row.IDNo != nil {
			t.Fatalf("sensitive columns leaked by default: %+v", row)
		}
	}
	if sum != 23000 || report.MetricValue("deposit_amount") != sum {
		t.Fatalf("drilldown sum=%d deposit=%d want 23000", sum, report.MetricValue("deposit_amount"))
	}
	visible, err := env.store.Drilldown(ctx, w64Scope("reports.view", "reports.sensitive"), "business_daily", w64Day, w64Currency, "user", "u1")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range visible {
		if row.Phone != nil && *row.Phone == "13800000001" && row.IDNo != nil && *row.IDNo == "ID1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("sensitive columns not revealed with permission: %+v", visible)
	}
}

func TestW64ExportUsesW0RequestContract(t *testing.T) {
	env := setupW64(t)
	ctx := context.Background()
	if err := env.store.EnsureDefinitions(ctx, w64Tenant); err != nil {
		t.Fatal(err)
	}
	job, err := env.store.RequestExport(ctx, w64Scope("reports.export"), "business_daily", "月度对账", 100, w64Day, w64Currency)
	if err != nil {
		t.Fatalf("RequestExport: %v", err)
	}
	if job.ID != "j2" || len(env.exporter.calls) != 1 {
		t.Fatalf("job=%+v calls=%+v", job, env.exporter.calls)
	}
	call := env.exporter.calls[0]
	if call.tenant != w64Tenant || call.actor != "ops1" || call.object != "business_daily" || call.purpose != "月度对账" || call.rows != 100 {
		t.Fatalf("export call=%+v", call)
	}
	query, ok := call.query.(map[string]any)
	if !ok || query["tenant_id"] != w64Tenant || query["day"] != w64Day || query["currency"] != w64Currency {
		t.Fatalf("export query=%+v", call.query)
	}
	mux := http.NewServeMux()
	env.store.RegisterReportRoutes(mux)
	rec := w64Request(t, mux, http.MethodPost, "/v1/admin/reports/business_daily/export?date=2026-12-01&currency=CNY", w64Scope("reports.export"))
	if rec.Code != http.StatusOK {
		t.Fatalf("export status=%d body=%s", rec.Code, rec.Body.String())
	}
	denied := w64Request(t, mux, http.MethodPost, "/v1/admin/reports/business_daily/export?date=2026-12-01&currency=CNY", w64Scope("reports.view"))
	if denied.Code != http.StatusForbidden {
		t.Fatalf("export without permission status=%d", denied.Code)
	}
}

func TestW64DataQualityAgentSummaryAndExportJobs(t *testing.T) {
	env := setupW64(t)
	ctx := context.Background()
	if err := env.store.EnsureDefinitions(ctx, w64Tenant); err != nil {
		t.Fatal(err)
	}
	checks, err := env.store.DataQuality(ctx, w64Scope("reports.view"))
	if err != nil || len(checks) != 1 || checks[0].TenantID != w64Tenant {
		t.Fatalf("DataQuality=%+v err=%v", checks, err)
	}
	summary, err := env.store.AgentSummary(ctx, W64Scope{TenantID: w64Tenant, UserID: "a1", AgentLine: "L1", Region: "CN", Permissions: []string{"reports.view"}}, w64Day, w64Currency)
	if err != nil {
		t.Fatalf("AgentSummary: %v", err)
	}
	if summary.TenantID != w64Tenant || summary.Line != "L1" || summary.Region != "CN" || summary.MetricValue("commission_cost") != 300 {
		t.Fatalf("AgentSummary=%+v", summary)
	}
	if _, err := env.store.AgentSummary(ctx, W64Scope{TenantID: "t2", UserID: "a9", AgentLine: "L2", Region: "US", Permissions: []string{"reports.view"}}, w64Day, w64Currency); err == nil {
		t.Fatal("cross-tenant agent summary must be denied")
	}
	jobs, err := env.store.ExportJobs(ctx, w64Scope("export.view"))
	if err != nil || len(jobs) != 1 || jobs[0].ID != "j1" {
		t.Fatalf("ExportJobs=%+v err=%v", jobs, err)
	}
	if _, err := env.store.ExportJobs(ctx, w64Scope("reports.view")); err == nil {
		t.Fatal("export.view required")
	}
	mux := http.NewServeMux()
	env.store.RegisterReportRoutes(mux)
	rec := w64Request(t, mux, http.MethodGet, "/v1/admin/export-jobs", w64Scope("export.view"))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "j1") {
		t.Fatalf("export-jobs status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = w64Request(t, mux, http.MethodGet, "/v1/admin/data-quality", w64Scope("reports.view"))
	if rec.Code != http.StatusOK {
		t.Fatalf("data-quality status=%d", rec.Code)
	}
	rec = w64Request(t, mux, http.MethodGet, "/v1/agent/reports/summary?date=2026-12-01&currency=CNY", W64Scope{TenantID: w64Tenant, UserID: "a1", AgentLine: "L1", Region: "CN", Permissions: []string{"reports.view"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("agent summary status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestW64DefinitionsRegisteredAndDrilldownRoute(t *testing.T) {
	env := setupW64(t)
	ctx := context.Background()
	if err := env.store.EnsureDefinitions(ctx, w64Tenant); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := env.pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s.report_definitions WHERE tenant_id='t1'`, w64ReportDSN)).Scan(&n); err != nil || n != len(W64ReportCodes) {
		t.Fatalf("definitions=%d err=%v want %d", n, err, len(W64ReportCodes))
	}
	mux := http.NewServeMux()
	env.store.RegisterReportRoutes(mux)
	rec := w64Request(t, mux, http.MethodGet, "/v1/admin/reports/business_daily/drilldown?date=2026-12-01&currency=CNY&dimension=user&dimension_id=u1", w64Scope("reports.view"))
	if rec.Code != http.StatusOK {
		t.Fatalf("drilldown status=%d body=%s", rec.Code, rec.Body.String())
	}
	var rows []W64DrilldownRow
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil || len(rows) != 2 {
		t.Fatalf("drilldown rows=%d err=%v", len(rows), err)
	}
	foreign := W64Scope{TenantID: "t2", UserID: "ops2", Permissions: []string{"export.view"}}
	rec = w64Request(t, mux, http.MethodGet, "/v1/admin/export-jobs", foreign)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "j1") {
		t.Fatalf("cross-tenant export-jobs leaked: %d %s", rec.Code, rec.Body.String())
	}
}

func TestW64ExportViewMigrationIdempotent(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), w64DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `DROP SCHEMA IF EXISTS w64_migration CASCADE; CREATE SCHEMA w64_migration`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DROP SCHEMA IF EXISTS w64_migration CASCADE`) })
	cfg, err := pgxpool.ParseConfig(w64DSN)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = "w64_migration"
	p, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	base, err := os.ReadFile("../../db/admin/migrations/001_rbac.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exec(ctx, string(base)); err != nil {
		t.Fatal(err)
	}
	migration, err := os.ReadFile("../../db/admin/migrations/008_export_view.sql")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := p.Exec(ctx, string(migration)); err != nil {
			t.Fatalf("apply 008 run %d: %v", i+1, err)
		}
	}
	var n int
	if err := p.QueryRow(ctx, `SELECT count(*) FROM permissions WHERE code='export.view'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("export.view rows=%d err=%v", n, err)
	}
}

func TestW64ExportJobUsesW0ApprovalAnd24hExpiry(t *testing.T) {
	ctx := context.Background()
	const schema = "w64_export"
	pool, err := pgxpool.New(ctx, w64DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `DROP SCHEMA IF EXISTS `+schema+` CASCADE; CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DROP SCHEMA IF EXISTS `+schema+` CASCADE`) })
	w64Apply(t, pool, schema, "../../db/admin/migrations/005_approvals.sql", "../../db/admin/migrations/006_export_jobs.sql")
	w64Exec(t, pool, schema, `INSERT INTO approval_flows (flow_code, version, steps, sla_minutes)
		VALUES ('export.job',1,'[{"step_no":1,"mode":"any","approvers":["dpo"]}]'::jsonb,60);`)
	approvals, err := approval.NewStore(pool, approval.Config{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	exporter, err := export.NewStore(pool, export.Config{
		Schema: schema, ApprovalSchema: schema, MaxRows: 50000, RateLimit: 10,
		LinkTTL: 24 * time.Hour, SigningKey: []byte("test-signing-key-32-bytes-long!!"),
	}, approvals)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewW64Store(pool, W64Config{ReportSchema: w64ReportDSN, AdminSchema: schema})
	if err != nil {
		t.Fatal(err)
	}
	store.SetExporter(exporter)
	job, err := store.RequestExport(ctx, w64Scope("reports.export"), "business_daily", "月度对账", 100, w64Day, w64Currency)
	if err != nil {
		t.Fatalf("RequestExport: %v", err)
	}
	if job.Status != export.JobPending {
		t.Fatalf("status=%d want pending", job.Status)
	}
	var flow, payload string
	if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT flow_code, payload::text FROM %s.approvals
		WHERE object_type='export_job' AND object_id=$1`, schema), job.ID).Scan(&flow, &payload); err != nil {
		t.Fatalf("approval link: %v", err)
	}
	if flow != "export.job" || !strings.Contains(payload, "月度对账") || !strings.Contains(payload, "business_daily") {
		t.Fatalf("approval flow=%s payload=%s", flow, payload)
	}
	if err := exporter.Approve(ctx, job.TenantID, job.ID); err != nil {
		t.Fatalf("approve: %v", err)
	}
	expired, err := exporter.ExpireStale(ctx, time.Now().UTC().Add(25*time.Hour))
	if err != nil || expired != 1 {
		t.Fatalf("ExpireStale=%d err=%v want 1", expired, err)
	}
	stored, err := exporter.Get(ctx, job.TenantID, job.ID)
	if err != nil || stored.Status != export.JobExpired {
		t.Fatalf("job status=%d err=%v want expired", stored.Status, err)
	}
}
