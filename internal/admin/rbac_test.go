package admin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"bcgame/internal/admin"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	rbacSchema      = "adm_w26_rbac"
	rbacAuditSchema = "adm_w26_rbac_audit"
)

func setupRBAC(t *testing.T) (*admin.Store, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, adminTestDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	for _, schema := range []string{rbacSchema, rbacAuditSchema} {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q`, schema, schema)); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, schema := range []string{rbacSchema, rbacAuditSchema} {
			_, _ = pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE`, schema))
		}
	})
	applyMigration(t, rbacSchema, "../../db/admin/migrations/001_rbac.sql")
	applyMigration(t, rbacAuditSchema, "../../db/report/migrations/001_admin_audit_logs.sql")
	store, err := admin.NewStore(pool, admin.Config{
		DepositSchema: rbacSchema, WithdrawSchema: rbacSchema, GameSchema: rbacSchema,
		AuthSchema: rbacSchema, AuditSchema: rbacAuditSchema, AdminSchema: rbacSchema,
	})
	if err != nil {
		t.Fatal(err)
	}
	return store, pool
}

func TestRBACBootstrapAndDatabaseAuthorization(t *testing.T) {
	store, pool := setupRBAC(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		INSERT INTO %q.admin_users (username,status) VALUES ('reviewer',1),('disabled',2);
		INSERT INTO %q.roles (tenant_id,code,name) VALUES ('t1','reviewer','Reviewer');
		INSERT INTO %q.role_permissions (role_id,permission_code)
		SELECT id,'risk.read' FROM %q.roles WHERE tenant_id='t1';
		INSERT INTO %q.admin_user_roles (user_id,role_id,assigned_by)
		SELECT u.id,r.id,'superadmin' FROM %q.admin_users u CROSS JOIN %q.roles r
		WHERE u.username='reviewer' AND r.tenant_id='t1';`, rbacSchema, rbacSchema, rbacSchema, rbacSchema, rbacSchema, rbacSchema, rbacSchema)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, token, actor, permission, tenant string
		want                                   int
	}{
		{"bootstrap", "superadmin", "superadmin", "rbac.write", "t1", http.StatusNoContent},
		{"database allowed", "reviewer-token", "reviewer", "risk.read", "t1", http.StatusNoContent},
		{"database denied", "reviewer-token", "reviewer", "risk.write", "t1", http.StatusForbidden},
		{"wrong tenant", "reviewer-token", "reviewer", "risk.read", "t2", http.StatusForbidden},
		{"unknown account", "other-token", "nobody", "risk.read", "t1", http.StatusForbidden},
		{"disabled account", "disabled-token", "disabled", "risk.read", "t1", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			protected := store.Authorize(tc.permission)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))
			handler := admin.Authenticate(tc.token, tc.actor, protected)
			req := httptest.NewRequest(http.MethodGet, "/v1/admin/risk/rules?tenant_id="+tc.tenant, nil)
			req.Header.Set("Authorization", "Bearer "+tc.token)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status=%d want=%d body=%s", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

func TestRBACQueriesAndRoleBinding(t *testing.T) {
	store, pool := setupRBAC(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		INSERT INTO %q.admin_users (username,status) VALUES ('alice',1),('bob',1);
		INSERT INTO %q.roles (tenant_id,code,name) VALUES ('t1','ops','Operations'),('t2','ops','Other operations');
		INSERT INTO %q.role_permissions (role_id,permission_code)
		SELECT id,'diffs.write' FROM %q.roles WHERE tenant_id='t1';`, rbacSchema, rbacSchema, rbacSchema, rbacSchema)); err != nil {
		t.Fatal(err)
	}
	handler := store.NewHandler("superadmin", "superadmin")
	request := func(method, target, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer superadmin")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	rec := request(http.MethodGet, "/v1/admin/rbac/users?tenant_id=t1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("users=%d %s", rec.Code, rec.Body.String())
	}
	var users []struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &users); err != nil || len(users) != 2 {
		t.Fatalf("users=%+v err=%v", users, err)
	}
	rec = request(http.MethodGet, "/v1/admin/rbac/roles?tenant_id=t1", "")
	var roles []struct {
		ID          int64    `json:"id"`
		TenantID    string   `json:"tenant_id"`
		Permissions []string `json:"permissions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &roles); err != nil || rec.Code != http.StatusOK || len(roles) != 1 || roles[0].TenantID != "t1" || len(roles[0].Permissions) != 1 || roles[0].Permissions[0] != "diffs.write" {
		t.Fatalf("roles=%+v status=%d err=%v", roles, rec.Code, err)
	}
	rec = request(http.MethodGet, "/v1/admin/rbac/permissions", "")
	var permissions []struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &permissions); err != nil || rec.Code != http.StatusOK || len(permissions) != 14 {
		t.Fatalf("permissions=%+v status=%d err=%v", permissions, rec.Code, err)
	}
	rec = request(http.MethodPut, fmt.Sprintf("/v1/admin/rbac/users/%d/roles", users[0].ID), fmt.Sprintf(`{"tenant_id":"t1","role_id":%d}`, roles[0].ID))
	if rec.Code != http.StatusNoContent && rec.Code != http.StatusOK {
		t.Fatalf("bind=%d %s", rec.Code, rec.Body.String())
	}
	rec = request(http.MethodPut, fmt.Sprintf("/v1/admin/rbac/users/%d/roles", users[0].ID), fmt.Sprintf(`{"tenant_id":"t2","role_id":%d}`, roles[0].ID))
	if rec.Code != http.StatusBadRequest && rec.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant bind=%d %s", rec.Code, rec.Body.String())
	}
	rec = request(http.MethodDelete, fmt.Sprintf("/v1/admin/rbac/users/%d/roles/%d?tenant_id=t1", users[0].ID, roles[0].ID), "")
	if rec.Code != http.StatusNoContent && rec.Code != http.StatusOK {
		t.Fatalf("unbind=%d %s", rec.Code, rec.Body.String())
	}
	for _, marker := range []string{"password", "token", "secret"} {
		if strings.Contains(rec.Body.String(), marker) {
			t.Fatalf("RBAC response leaks %q", marker)
		}
	}
}

func TestExistingRoutesRequireFineGrainedPermissions(t *testing.T) {
	store, pool := setupRBAC(t)
	if _, err := pool.Exec(context.Background(), fmt.Sprintf(`
		INSERT INTO %q.admin_users (username,status) VALUES ('risk-only',1);
		INSERT INTO %q.roles (tenant_id,code,name) VALUES ('t1','risk','Risk');
		INSERT INTO %q.role_permissions (role_id,permission_code)
		SELECT id,'risk.read' FROM %q.roles WHERE tenant_id='t1';
		INSERT INTO %q.admin_user_roles (user_id,role_id,assigned_by)
		SELECT u.id,r.id,'superadmin' FROM %q.admin_users u CROSS JOIN %q.roles r
		WHERE u.username='risk-only' AND r.tenant_id='t1';`, rbacSchema, rbacSchema, rbacSchema, rbacSchema, rbacSchema, rbacSchema, rbacSchema)); err != nil {
		t.Fatal(err)
	}
	handler := store.NewHandler("database-token", "risk-only")
	for _, tc := range []struct {
		method string
		target string
		want   int
	}{
		{http.MethodGet, "/v1/admin/diffs?tenant_id=t1", http.StatusForbidden},
		{http.MethodPost, "/v1/admin/diffs/1/close", http.StatusForbidden},
		{http.MethodGet, "/v1/admin/rbac/users?tenant_id=t1", http.StatusForbidden},
	} {
		req := httptest.NewRequest(tc.method, tc.target, nil)
		req.Header.Set("Authorization", "Bearer database-token")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("%s %s=%d want=%d", tc.method, tc.target, rec.Code, tc.want)
		}
	}
}
