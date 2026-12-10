package admin

import (
	"context"
	"net/http"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestOpsPermissionAlternatesExtendsWithoutReplacing pins the W0 merge rule:
// only the two collided GET routes gain an alternate code, primary codes stay
// untouched, and non-GET or unrelated routes gain nothing.
func TestOpsPermissionAlternatesExtendsWithoutReplacing(t *testing.T) {
	cases := []struct {
		method, path string
		primary      string
		want         []string
	}{
		{http.MethodGet, "/v1/admin/bets", "reports.view", []string{"bob.view"}},
		{http.MethodGet, "/v1/admin/tickets", "tickets.view", []string{"cs.view"}},
		{http.MethodPost, "/v1/admin/bets", "", nil},
		{http.MethodGet, "/v1/admin/deposits", "reports.view", nil},
		{http.MethodGet, "/v1/admin/bets/b1", "", nil},
	}
	for _, tc := range cases {
		req, err := http.NewRequest(tc.method, tc.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := routePermission(req); got != tc.primary {
			t.Fatalf("routePermission %s %s = %q, want primary %q", tc.method, tc.path, got, tc.primary)
		}
		got := OpsPermissionAlternates(req)
		if len(got) != len(tc.want) {
			t.Fatalf("alternates %s %s = %v, want %v", tc.method, tc.path, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("alternates %s %s = %v, want %v", tc.method, tc.path, got, tc.want)
			}
		}
	}
}

func TestOpsRoutePermissionsCoverFourDomains(t *testing.T) {
	want := map[string]string{
		"GET /v1/admin/bets":                            "bob.view",
		"GET /v1/admin/bets/{id}":                       "bob.view",
		"GET /v1/admin/bet-exceptions":                  "bob.view",
		"POST /v1/admin/bet-exceptions/{id}/claim":      "bob.operate",
		"POST /v1/admin/bet-exceptions/{id}/resolve":    "bob.operate",
		"POST /v1/admin/bets/supplement":                "bob.operate",
		"POST /v1/admin/bets/{id}/cancel":               "bob.operate",
		"POST /v1/admin/bets/{id}/void":                 "bob.operate",
		"POST /v1/admin/bets/{id}/recalc":               "bob.operate",
		"POST /v1/admin/bet-adjustments/{id}/approve":   "bob.approve",
		"POST /v1/admin/bet-adjustments/{id}/review":    "bob.review",
		"GET /v1/admin/content":                         "cms.view",
		"POST /v1/admin/content":                        "cms.manage",
		"POST /v1/admin/content/{id}/publish":           "cms.review",
		"POST /v1/admin/content/{id}/offline":           "cms.manage",
		"POST /v1/admin/content/{id}/rollback":          "cms.manage",
		"POST /v1/admin/media":                          "cms.manage",
		"GET /v1/admin/legal":                           "cms.view",
		"POST /v1/admin/legal":                          "cms.manage",
		"GET /v1/admin/tickets":                         "cs.view",
		"POST /v1/admin/tickets/{id}/assign":            "cs.supervise",
		"POST /v1/admin/tickets/{id}/escalate":          "cs.supervise",
		"POST /v1/admin/tickets/{id}/resolve":           "cs.operate",
		"GET /v1/admin/support/sessions":                "cs.view",
		"POST /v1/admin/support/sessions/{id}/transfer": "cs.supervise",
		"GET /v1/admin/disputes":                        "cs.dispute",
		"POST /v1/admin/disputes/{id}/decide":           "cs.dispute",
		"POST /v1/admin/reports/{code}/export":          "reports.export",
		"GET /v1/admin/data-quality":                    "reports.view",
		"GET /v1/admin/export-jobs":                     "export.approve",
		"POST /v1/admin/export-jobs/{id}/approve":       "export.approve",
	}
	got := OpsRoutePermissions()
	for key, permission := range want {
		if got[key] != permission {
			t.Fatalf("%s = %q, want %q", key, got[key], permission)
		}
	}
}

func TestOpsPermissionCodesAreUnique(t *testing.T) {
	seen := map[string]bool{}
	for _, code := range OpsPermissionCodes() {
		if seen[code] {
			t.Fatalf("duplicate permission code %q", code)
		}
		seen[code] = true
	}
	for _, required := range []string{"bob.view", "bob.operate", "bob.approve", "bob.review", "cms.manage", "cms.review", "cs.dispute", "reports.export", "export.approve"} {
		if !seen[required] {
			t.Fatalf("missing permission code %q", required)
		}
	}
}

func opsTestDSN() string {
	if v := os.Getenv("TEST_DATABASE_URL"); v != "" {
		return v
	}
	return "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
}

// TestOpsPermissionSeedAppliesToPostgres verifies 007_ops_permissions.sql
// against a real PostgreSQL instance: the migration inserts exactly the
// codes from OpsPermissionCodes() and is idempotent.
func TestOpsPermissionSeedAppliesToPostgres(t *testing.T) {
	ctx := context.Background()
	const schema = "adm_admin_ops"

	pool, err := pgxpool.New(ctx, opsTestDSN())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("ping: %v", err)
	}

	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("reset schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
	})

	// 007 depends on the permissions table from 001_rbac.sql.
	for _, path := range []string{
		"../../db/admin/migrations/001_rbac.sql",
		"../../db/admin/migrations/007_ops_permissions.sql",
	} {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if _, err := pool.Exec(ctx, "SET search_path TO "+schema); err != nil {
			t.Fatalf("set search_path: %v", err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", path, err)
		}
	}

	want := map[string]bool{"reports.view": true}
	for _, code := range OpsPermissionCodes() {
		want[code] = true
	}
	rows, err := pool.Query(ctx,
		"SELECT code FROM permissions WHERE code LIKE 'bob.%%' OR code LIKE 'cms.%%' OR code LIKE 'cs.%%' OR code IN ('reports.export', 'reports.view', 'export.approve')")
	if err != nil {
		t.Fatalf("query seeded codes: %v", err)
	}
	defer rows.Close()
	seeded := map[string]bool{}
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			t.Fatalf("scan: %v", err)
		}
		seeded[code] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	for code := range want {
		if !seeded[code] {
			t.Fatalf("permission %q not seeded by 007_ops_permissions.sql", code)
		}
	}
	if len(seeded) != len(want) {
		t.Fatalf("seeded %d ops codes, want %d", len(seeded), len(want))
	}

	// Idempotency: re-apply 007 must not fail (ON CONFLICT DO NOTHING).
	body, err := os.ReadFile("../../db/admin/migrations/007_ops_permissions.sql")
	if err != nil {
		t.Fatalf("read 007: %v", err)
	}
	if _, err := pool.Exec(ctx, string(body)); err != nil {
		t.Fatalf("re-apply 007: %v", err)
	}
}
