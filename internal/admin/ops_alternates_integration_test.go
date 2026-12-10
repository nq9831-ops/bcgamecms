package admin

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestAuthorizeRoutesAcceptsMigratedOpsCode proves the W0 "extend, never
// replace" merge rule end to end: an operator holding only bob.view (the new
// BOB code) can still reach GET /v1/admin/bets whose primary code remains
// reports.view. An operator with neither code is still denied.
func TestAuthorizeRoutesAcceptsMigratedOpsCode(t *testing.T) {
	ctx := context.Background()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		base = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
	}
	schema := fmt.Sprintf("adm_alt_%d", time.Now().UnixNano())
	pool, err := pgxpool.New(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		pool.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
		pool.Close()
	})
	for _, path := range []string{
		"../../db/admin/migrations/001_rbac.sql",
		"../../db/admin/migrations/007_ops_permissions.sql",
	} {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		// The migrations are written for the public search path; run them inside
		// the isolated schema via search_path so they do not touch shared tables.
		if _, err := pool.Exec(ctx, "SET search_path TO "+schema); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", path, err)
		}
	}
	// Seed two operators: one with only the migrated code, one with none.
	for _, stmt := range []string{
		`INSERT INTO admin_users (username, status) VALUES ('bob_only', 1), ('no_perms', 1)`,
		`INSERT INTO roles (tenant_id, code, name) VALUES ('t1', 'bob_role', 'BOB')`,
		`INSERT INTO role_permissions (tenant_id, role_id, permission_code) VALUES ('t1', (SELECT id FROM roles WHERE code='bob_role'), 'bob.view')`,
		`INSERT INTO admin_user_roles (tenant_id, admin_user_id, role_id) VALUES ('t1', (SELECT id FROM admin_users WHERE username='bob_only'), (SELECT id FROM roles WHERE code='bob_role'))`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	store, err := NewStore(pool, Config{
		DepositSchema: schema, WithdrawSchema: schema, GameSchema: schema,
		AuthSchema: schema, AuditSchema: schema, AdminSchema: schema,
	})
	if err != nil {
		t.Fatal(err)
	}
	allow := store.authorizeRoutes(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	for _, tc := range []struct {
		actor string
		want  int
	}{
		{"bob_only", http.StatusOK},
		{"no_perms", http.StatusForbidden},
	} {
		req := httptest.NewRequest(http.MethodGet, "/v1/admin/bets?tenant_id=t1", nil)
		req = req.WithContext(context.WithValue(req.Context(), actorContextKey{}, tc.actor))
		rec := httptest.NewRecorder()
		allow.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("actor %s: status = %d, want %d; body=%s", tc.actor, rec.Code, tc.want, rec.Body.String())
		}
	}
}
