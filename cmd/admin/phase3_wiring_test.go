package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestWirePhase3FailSoft proves the opt-in gating: no support/report schemas →
// no registrations and no boot error (existing deployments unaffected).
func TestWirePhase3FailSoft(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), defaultDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	cfg := schemaConfig{
		Support: "phase3_missing_support", Report: "phase3_missing_report",
		Admin: "phase3_missing_admin", Game: "phase3_missing_game",
	}
	regs, err := wirePhase3Domains(pool, cfg, "ops", nil)
	if err != nil {
		t.Fatalf("fail-soft wiring returned error: %v", err)
	}
	if len(regs) != 0 {
		t.Fatalf("expected 0 registrations on unmigrated schemas, got %d", len(regs))
	}
}

// TestPhase3W64ScopeIsServerDerived verifies the reporting scope is built only
// from server-trusted inputs (authorized tenant + configured actor). No request
// query parameter can influence tenant/user — this is the identity-model
// boundary required by roadmap §22.
func TestPhase3W64ScopeIsServerDerived(t *testing.T) {
	scope := phase3W64Scope("tenant-a", "report-actor")
	if scope.TenantID != "tenant-a" || scope.UserID != "report-actor" {
		t.Fatalf("unexpected scope: %+v", scope)
	}
	if !scope.HasPermission("reports.view") || !scope.HasPermission("reports.export") || !scope.HasPermission("export.view") {
		t.Fatalf("scope missing required permissions: %+v", scope.Permissions)
	}
	// A query-param attacker value has no path into the scope constructor;
	// an empty authorized tenant yields an empty tenant (handler rejects 401).
	empty := phase3W64Scope("", "report-actor")
	if empty.TenantID != "" {
		t.Fatal("empty authorized tenant must not be fabricated")
	}
}

// TestWirePhase3W64Registration checks that a migrated report/admin schema
// mounts the report routes and the W64 handler sees a server-built scope.
func TestWirePhase3W64Registration(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), defaultDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	const (
		reportSchema = "phase3_w64_report"
		adminSchema  = "phase3_w64_admin"
	)
	ctx := context.Background()
	for _, schema := range []string{reportSchema, adminSchema} {
		if _, err := pool.Exec(ctx, `DROP SCHEMA IF EXISTS `+schema+` CASCADE; CREATE SCHEMA `+schema); err != nil {
			t.Fatal(err)
		}
		defer pool.Exec(context.Background(), `DROP SCHEMA IF EXISTS `+schema+` CASCADE`)
	}
	// Minimal table the wiring gate checks; the report handler will fail on
	// missing query tables, but must NOT answer 401 (scope is injected).
	if _, err := pool.Exec(ctx, `CREATE TABLE `+reportSchema+`.report_definitions
		(code text PRIMARY KEY, title text, sql_template text, category text, owner text, version int, status int, updated_at timestamptz)`); err != nil {
		t.Fatal(err)
	}

	cfg := schemaConfig{Report: reportSchema, Admin: adminSchema, Game: "public"}
	regs, err := wirePhase3Domains(pool, cfg, "report-actor", nil)
	if err != nil {
		t.Fatalf("wire: %v", err)
	}
	if len(regs) != 1 {
		t.Fatalf("expected 1 W64 registration, got %d", len(regs))
	}
	mux := http.NewServeMux()
	regs[0](mux)
	// No authorized tenant in this bare mux → scope.TenantID empty → the
	// handler's own guard rejects, but the point is the route is mounted (not 404)
	// and the injected scope path executes without panic.
	r := httptest.NewRequest(http.MethodGet, "/v1/admin/reports/daily?user_id=attacker", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, r)
	if rec.Code == http.StatusNotFound {
		t.Fatal("report routes were not registered")
	}
}

// TestWirePhase3W62Registration checks that a migrated support schema mounts
// the dispute routes with nil evidence/approval deps degrading safely.
func TestWirePhase3W62Registration(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), defaultDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	const supportSchema = "phase3_w62_support"
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `DROP SCHEMA IF EXISTS phase3_w62_support CASCADE; CREATE SCHEMA phase3_w62_support`); err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(context.Background(), `DROP SCHEMA IF EXISTS phase3_w62_support CASCADE`)
	applyCommandMigration(t, supportSchema, "../../db/support/migrations/005_cs_dispute.sql")

	cfg := schemaConfig{Support: supportSchema, Game: "phase3_no_game"}
	regs, err := wirePhase3Domains(pool, cfg, "ops", nil)
	if err != nil {
		t.Fatalf("wire: %v", err)
	}
	if len(regs) != 1 {
		t.Fatalf("expected 1 W62 registration, got %d", len(regs))
	}
	mux := http.NewServeMux()
	regs[0](mux)
	r := httptest.NewRequest(http.MethodGet, "/v1/admin/disputes/stats", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, r)
	if rec.Code == http.StatusNotFound {
		t.Fatal("dispute routes were not registered")
	}
}
