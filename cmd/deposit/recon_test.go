package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"bcgame/internal/admin"
	"bcgame/internal/deposit"
	"bcgame/internal/recon"
)

type depositStatementFetcher struct {
	statement recon.Statement
	err       error
}

func (f depositStatementFetcher) Fetch(context.Context, recon.Source) (recon.Statement, error) {
	return f.statement, f.err
}

func TestLoadReconSources(t *testing.T) {
	valid := `[{"name":"bank","url":"https://channel.invalid/statement","tenant_id":"t1","channel_id":"ch1","kind":"deposit","format":"csv","headers":{"Authorization":"Bearer secret"}}]`
	sources, err := loadReconSources(valid)
	if err != nil || len(sources) != 1 || sources[0].Name != "bank" || sources[0].Headers["Authorization"] != "Bearer secret" {
		t.Fatalf("sources = %+v, %v", sources, err)
	}
	if empty, err := loadReconSources(""); err != nil || len(empty) != 0 {
		t.Fatalf("empty sources = %+v, %v", empty, err)
	}
	for _, raw := range []string{
		`not-json`,
		`[{"name":"bad","url":"file:///etc/passwd","tenant_id":"t1","channel_id":"ch1","kind":"deposit","format":"csv"}]`,
		`[{"name":"bad","url":"https://channel.invalid","tenant_id":"t1","channel_id":"ch1","kind":"deposit","format":"csv","unknown":true}]`,
		`[{"name":"bad","url":"https://channel.invalid","tenant_id":"t1","channel_id":"ch1","kind":"deposit","format":"csv"},{"name":"bad","url":"https://channel.invalid/2","tenant_id":"t1","channel_id":"ch1","kind":"deposit","format":"csv"}]`,
	} {
		if _, err := loadReconSources(raw); err == nil || strings.Contains(err.Error(), "Authorization") {
			t.Fatalf("invalid config %s error = %v", raw, err)
		}
	}
}

func TestInternalReconRunUsesRBAC(t *testing.T) {
	base, pool := setupHandlerWithPool(t, map[string]deposit.Adapter{})
	ctx := context.Background()
	adminSchema := "recon_run_admin"
	reportSchema := "recon_run_report"
	for _, schema := range []string{adminSchema, reportSchema} {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q;`, schema, schema)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE;`, schema)); err != nil {
				t.Errorf("drop %s: %v", schema, err)
			}
		})
	}
	adminPool := mustPool(t, resolveTestDSN("postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path="+adminSchema))
	t.Cleanup(adminPool.Close)
	reportPool := mustPool(t, resolveTestDSN("postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path="+reportSchema))
	t.Cleanup(reportPool.Close)
	runMigration(t, adminPool, "../../db/admin/migrations/001_rbac.sql")
	runMigration(t, adminPool, "../../db/recon/migrations/004_recon_permissions.sql")
	runMigration(t, reportPool, "../../db/report/migrations/001_admin_audit_logs.sql")
	if _, err := adminPool.Exec(ctx, `
		INSERT INTO admin_users (id, username, status) OVERRIDING SYSTEM VALUE VALUES (1, 'recon-runner', 1);
		INSERT INTO roles (id, tenant_id, code, name) OVERRIDING SYSTEM VALUE VALUES (1, 't1', 'recon', 'Recon');
		INSERT INTO admin_user_roles (tenant_id, admin_user_id, role_id) VALUES ('t1', 1, 1);`); err != nil {
		t.Fatal(err)
	}
	adminStore, err := admin.NewStore(adminPool, admin.Config{
		DepositSchema: "deposit_cmd", WithdrawSchema: "withdraw", GameSchema: "game",
		AuthSchema: "auth", AuditSchema: reportSchema, AdminSchema: adminSchema,
	})
	if err != nil {
		t.Fatal(err)
	}
	baseHandler := base.(*handler)
	baseHandler.adminStore = adminStore
	baseHandler.adminActor = "recon-runner"
	statement := recon.Statement{Format: "csv", Body: []byte("channel_order_id,merchant_order_id,amount_minor,currency,status,occurred_at,direction\nchannel-rbac,,100,CNY,SUCCESS,2026-01-10T01:00:00Z,in\n")}
	runner, err := recon.NewStatementRunner(baseHandler.recon, depositStatementFetcher{statement: statement}, []recon.Source{{Name: "deposit", URL: "https://channel.invalid", TenantID: "t1", ChannelID: "ch1", Kind: "deposit", Format: "csv"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	baseHandler.reconRunner = runner

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/internal/recon/run", strings.NewReader(`{"source":"deposit","tenant_id":"t1","biz_date":"2026-01-10","operator_id":"attacker"}`))
	req.Header.Set("Authorization", "Bearer "+cmdAdminToken)
	req.Header.Set("Content-Type", "application/json")
	base.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unprivileged run = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := adminPool.Exec(ctx, `INSERT INTO role_permissions (tenant_id, role_id, permission_code) VALUES ('t1', 1, 'recon.run')`); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/internal/recon/run", strings.NewReader(`{"source":"deposit","tenant_id":"t1","biz_date":"2026-01-10","operator_id":"attacker"}`))
	req.Header.Set("Authorization", "Bearer "+cmdAdminToken)
	req.Header.Set("Content-Type", "application/json")
	base.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("authorized run = %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/internal/recon/run", strings.NewReader(`{"source":"deposit","tenant_id":"t2","biz_date":"2026-01-10"}`))
	req.Header.Set("Authorization", "Bearer "+cmdAdminToken)
	req.Header.Set("Content-Type", "application/json")
	base.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross tenant run = %d %s", rec.Code, rec.Body.String())
	}
	var actor string
	var status int
	if err := reportPool.QueryRow(ctx, `SELECT actor, status_code FROM admin_audit_logs ORDER BY id DESC LIMIT 1`).Scan(&actor, &status); err != nil || actor != "recon-runner" || status != http.StatusForbidden {
		t.Fatalf("audit = %q/%d, %v", actor, status, err)
	}
}

func TestInternalReconRunEndpoint(t *testing.T) {
	base, pool := setupHandlerWithPool(t, map[string]deposit.Adapter{})
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO deposit_orders
		(id, tenant_id, user_id, channel_id, amount_minor, currency, status, channel_order_id, idempotency_key, expires_at, paid_at)
		VALUES ('wd-source-order', 't1', 'u1', 'ch1', 100, 'CNY', 4, 'channel-source', 'source-key', now()+interval '1 day', '2026-01-10T01:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	statement := recon.Statement{Format: "csv", Body: []byte("channel_order_id,merchant_order_id,amount_minor,currency,status,occurred_at,direction\nchannel-source,wd-source-order,100,CNY,SUCCESS,2026-01-10T01:00:00Z,in\n")}
	runner, err := recon.NewStatementRunner(nil, depositStatementFetcher{statement: statement}, []recon.Source{{Name: "deposit", URL: "https://channel.invalid", TenantID: "t1", ChannelID: "ch1", Kind: "deposit", Format: "csv"}}, nil)
	if !errors.Is(err, recon.ErrInvalidSource) || runner != nil {
		t.Fatalf("nil store runner = %+v, %v", runner, err)
	}
	// Reuse the store owned by the existing handler to exercise the real route.
	baseHandler := base.(*handler)
	runner, err = recon.NewStatementRunner(baseHandler.recon, depositStatementFetcher{statement: statement}, []recon.Source{{Name: "deposit", URL: "https://channel.invalid", TenantID: "t1", ChannelID: "ch1", Kind: "deposit", Format: "csv"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	baseHandler.reconRunner = runner

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/internal/recon/run", strings.NewReader(`{"source":"deposit","biz_date":"2026-01-10","operator_id":"attacker"}`))
	req.Header.Set("Authorization", "Bearer "+cmdAdminToken)
	base.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("run = %d %s", rec.Code, rec.Body.String())
	}
	var report recon.RunReport
	if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil || report.Imported != 1 {
		t.Fatalf("report = %+v, %v body=%s", report, err, rec.Body.String())
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM deposit_orders WHERE status=4`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("run changed order state: count=%d err=%v", count, err)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/internal/recon/run", strings.NewReader(`{"source":"deposit","biz_date":"2026-01-10"}`))
	base.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated run = %d", rec.Code)
	}

	baseHandler.reconRunner, err = recon.NewStatementRunner(baseHandler.recon, depositStatementFetcher{err: recon.ErrStatementRejected}, []recon.Source{{Name: "deposit", URL: "https://channel.invalid?token=secret", TenantID: "t1", ChannelID: "ch1", Kind: "deposit", Format: "csv"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/internal/recon/run", strings.NewReader(`{"source":"deposit","biz_date":"2026-01-10"}`))
	req.Header.Set("Authorization", "Bearer "+cmdAdminToken)
	base.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("failed run = %d %s", rec.Code, rec.Body.String())
	}
}
