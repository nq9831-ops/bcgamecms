package admin_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"bcgame/internal/admin"

	"github.com/jackc/pgx/v5/pgxpool"
)

func setupRBACStore(t *testing.T) testEnv {
	t.Helper()
	env := setupRBACSchema(t)
	execInSchema(t, rbacTestSchema, `
		INSERT INTO admin_users (id, username, status) OVERRIDING SYSTEM VALUE VALUES (1, 'admin-7', 1);
		INSERT INTO roles (id, tenant_id, code, name) OVERRIDING SYSTEM VALUE VALUES
			(1, 't1', 'reviewer', 'Reviewer'),
			(2, 't2', 'reviewer', 'Reviewer');
		INSERT INTO role_permissions (tenant_id, role_id, permission_code) VALUES
			('t1', 1, 'diffs.view'),
			('t2', 2, 'diffs.view');
		INSERT INTO admin_user_roles (tenant_id, admin_user_id, role_id) VALUES ('t1', 1, 1);`)
	return env
}

func setupRBACSchema(t *testing.T) testEnv {
	t.Helper()
	env := setupAdmin(t)
	if _, err := env.pool.Exec(context.Background(), `
		DROP SCHEMA IF EXISTS adm_admin_rbac CASCADE;
		CREATE SCHEMA adm_admin_rbac;`); err != nil {
		t.Fatalf("reset rbac schema: %v", err)
	}
	t.Cleanup(func() {
		if _, err := env.pool.Exec(context.Background(), `DROP SCHEMA IF EXISTS adm_admin_rbac CASCADE`); err != nil {
			t.Errorf("drop rbac schema: %v", err)
		}
	})
	applyMigration(t, rbacTestSchema, "../../db/admin/migrations/001_rbac.sql")
	store, err := admin.NewStore(env.pool, admin.Config{
		DepositSchema: depositTestSchema, WithdrawSchema: withdrawTestSchema,
		GameSchema: gameTestSchema, AuthSchema: authTestSchema, AuditSchema: auditTestSchema,
		AdminSchema: rbacTestSchema,
	})
	if err != nil {
		t.Fatalf("NewStore with RBAC schema: %v", err)
	}
	env.store = store
	return env
}

func TestRBACMigratesPermissionsWithoutPrincipals(t *testing.T) {
	env := setupRBACSchema(t)
	permissions, err := env.store.ListPermissions(context.Background())
	if err != nil {
		t.Fatalf("ListPermissions: %v", err)
	}
	got := make([]string, len(permissions))
	for i, permission := range permissions {
		got[i] = permission.Code
	}
	want := []string{
		"diffs.approve_credit", "diffs.close", "diffs.reject", "diffs.request_credit", "diffs.view",
		"kyc.files", "kyc.review", "kyc.view", "rbac.manage", "rbac.view",
		"reports.manage", "reports.view", "risk.rules.manage", "risk.rules.view",
		"tickets.manage", "tickets.view", "withdrawals.approve", "withdrawals.payout",
		"withdrawals.reject", "withdrawals.view",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("permission codes = %v, want %v", got, want)
	}
	for _, table := range []string{"admin_users", "roles", "admin_user_roles", "role_permissions"} {
		var count int
		if err := env.pool.QueryRow(context.Background(), `SELECT count(*) FROM adm_admin_rbac.`+table).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if count != 0 {
			t.Fatalf("migration seeded %d rows into %s", count, table)
		}
	}
}

func TestRBACStoreListsUsersAndRolesByTenant(t *testing.T) {
	env := setupRBACStore(t)
	ctx := context.Background()
	users, err := env.store.ListAdminUsers(ctx, "t1")
	if err != nil {
		t.Fatalf("ListAdminUsers(t1): %v", err)
	}
	wantUsers := []admin.AdminUser{{
		ID: 1, Username: "admin-7", Status: 1,
		Roles: []admin.Role{{
			ID: 1, TenantID: "t1", Code: "reviewer", Name: "Reviewer",
			Permissions: []string{"diffs.view"},
		}},
	}}
	if !reflect.DeepEqual(users, wantUsers) {
		t.Fatalf("t1 users = %+v, want %+v", users, wantUsers)
	}
	other, err := env.store.ListAdminUsers(ctx, "t2")
	if err != nil || len(other) != 0 || other == nil {
		t.Fatalf("t2 users = %+v, err=%v; want non-nil empty slice", other, err)
	}
	roles, err := env.store.ListRoles(ctx, "t1")
	if err != nil {
		t.Fatalf("ListRoles(t1): %v", err)
	}
	wantRoles := wantUsers[0].Roles
	if !reflect.DeepEqual(roles, wantRoles) {
		t.Fatalf("t1 roles = %+v, want %+v", roles, wantRoles)
	}
	otherRoles, err := env.store.ListRoles(ctx, "t2")
	if err != nil || len(otherRoles) != 1 {
		t.Fatalf("t2 roles = %+v, err=%v", otherRoles, err)
	}
	if otherRoles[0].ID != 2 || otherRoles[0].TenantID != "t2" || !reflect.DeepEqual(otherRoles[0].Permissions, []string{"diffs.view"}) {
		t.Fatalf("t2 roles = %+v", otherRoles)
	}
}

func TestRBACStoreBindsAndUnbindsTenantRoles(t *testing.T) {
	env := setupRBACStore(t)
	ctx := context.Background()
	if err := env.store.BindUserRole(ctx, "t2", 1, 2); err != nil {
		t.Fatalf("BindUserRole: %v", err)
	}
	if err := env.store.BindUserRole(ctx, "t2", 1, 2); err != nil {
		t.Fatalf("repeated BindUserRole must be idempotent: %v", err)
	}
	users, err := env.store.ListAdminUsers(ctx, "t2")
	if err != nil {
		t.Fatalf("ListAdminUsers(t2): %v", err)
	}
	if len(users) != 1 || len(users[0].Roles) != 1 || users[0].Roles[0].ID != 2 || users[0].Roles[0].TenantID != "t2" {
		t.Fatalf("t2 users after bind = %+v", users)
	}
	if err := env.store.UnbindUserRole(ctx, "t2", 1, 2); err != nil {
		t.Fatalf("UnbindUserRole: %v", err)
	}
	if err := env.store.UnbindUserRole(ctx, "t2", 1, 2); err != nil {
		t.Fatalf("repeated UnbindUserRole must be idempotent: %v", err)
	}
	users, err = env.store.ListAdminUsers(ctx, "t2")
	if err != nil || len(users) != 0 || users == nil {
		t.Fatalf("t2 users after unbind = %+v, err=%v", users, err)
	}
	var count int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM adm_admin_rbac.admin_user_roles`).Scan(&count); err != nil {
		t.Fatalf("count bindings: %v", err)
	}
	if count != 1 {
		t.Fatalf("binding count = %d, want original t1 binding only", count)
	}
}

func TestRBACStoreRejectsCrossTenantAndMissingRoles(t *testing.T) {
	env := setupRBACStore(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		tenant string
		userID int64
		roleID int64
		want   error
	}{
		{name: "bind cross tenant", tenant: "t2", userID: 1, roleID: 1, want: admin.ErrRoleNotFound},
		{name: "bind missing role", tenant: "t2", userID: 1, roleID: 99, want: admin.ErrRoleNotFound},
		{name: "bind missing user", tenant: "t2", userID: 99, roleID: 2, want: admin.ErrAdminUserNotFound},
		{name: "unbind cross tenant", tenant: "t2", userID: 1, roleID: 1, want: admin.ErrRoleNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			if tc.name == "unbind cross tenant" {
				err = env.store.UnbindUserRole(ctx, tc.tenant, tc.userID, tc.roleID)
			} else {
				err = env.store.BindUserRole(ctx, tc.tenant, tc.userID, tc.roleID)
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
	users, err := env.store.ListAdminUsers(ctx, "t2")
	if err != nil || len(users) != 0 {
		t.Fatalf("rejected mutations changed t2 membership: users=%+v err=%v", users, err)
	}
}

func TestRBACBootstrapModeUsesExistingSearchPath(t *testing.T) {
	setupRBACStore(t)
	cfg, err := pgxpool.ParseConfig(adminTestDSN)
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = rbacTestSchema
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("connect pool: %v", err)
	}
	defer pool.Close()
	store, err := admin.NewStore(pool, admin.Config{
		DepositSchema: depositTestSchema, WithdrawSchema: withdrawTestSchema,
		GameSchema: gameTestSchema, AuthSchema: authTestSchema, AuditSchema: auditTestSchema,
	})
	if err != nil {
		t.Fatalf("NewStore with empty AdminSchema: %v", err)
	}
	permissions, err := store.ListPermissions(context.Background())
	if err != nil || len(permissions) != 20 {
		t.Fatalf("bootstrap ListPermissions: count=%d err=%v", len(permissions), err)
	}
}

func TestRBACRoutesAreAuthenticatedAndTenantScoped(t *testing.T) {
	env := setupRBACStore(t)
	grantAdminPermission(t, env, "rbac.view", "t1", "t2")
	grantAdminPermission(t, env, "rbac.manage", "t1", "t2")
	if _, err := env.pool.Exec(context.Background(), `INSERT INTO `+rbacTestSchema+`.admin_user_roles VALUES ('t2', 1, 2)`); err != nil {
		t.Fatal(err)
	}
	handler := authenticatedHandler(env.store)
	token := "Bearer " + adminTestToken
	for _, path := range []string{
		"/v1/admin/rbac/users?tenant_id=t1",
		"/v1/admin/rbac/roles?tenant_id=t1",
		"/v1/admin/rbac/permissions",
		"/v1/admin/rbac/users/1/roles",
		"/v1/admin/rbac/users/1/roles/1",
	} {
		if rec := serveRequest(t, handler, path, ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s = %d, want 401", path, rec.Code)
		}
	}
	users := decodePage[admin.AdminUser](t, serveRequest(t, handler, "/v1/admin/rbac/users?tenant_id=t1", token))
	if len(users.Items) != 1 || users.Items[0].Username != "admin-7" || len(users.Items[0].Roles) != 1 {
		t.Fatalf("users route = %+v", users)
	}
	roles := decodePage[admin.Role](t, serveRequest(t, handler, "/v1/admin/rbac/roles?tenant_id=t2", token))
	if len(roles.Items) != 1 || roles.Items[0].TenantID != "t2" || !reflect.DeepEqual(roles.Items[0].Permissions, []string{"diffs.view", "rbac.manage", "rbac.view"}) {
		t.Fatalf("roles route = %+v", roles)
	}
	permissions := decodePage[admin.Permission](t, serveRequest(t, handler, "/v1/admin/rbac/permissions", token))
	if len(permissions.Items) != 20 {
		t.Fatalf("permissions route count = %d, want 20", len(permissions.Items))
	}
	bind := serveRBACRequest(t, handler, http.MethodPost, "/v1/admin/rbac/users/1/roles", `{"tenant_id":"t2","role_id":2}`, token)
	if bind.Code != http.StatusNoContent || bind.Body.Len() != 0 {
		t.Fatalf("bind = %d %q, want 204", bind.Code, bind.Body.String())
	}
	users = decodePage[admin.AdminUser](t, serveRequest(t, handler, "/v1/admin/rbac/users?tenant_id=t2", token))
	if len(users.Items) != 1 || len(users.Items[0].Roles) != 1 || users.Items[0].Roles[0].ID != 2 {
		t.Fatalf("t2 users after HTTP bind = %+v", users)
	}
	unbind := serveRBACRequest(t, handler, http.MethodDelete, "/v1/admin/rbac/users/1/roles/2?tenant_id=t2", "", token)
	if unbind.Code != http.StatusNoContent || unbind.Body.Len() != 0 {
		t.Fatalf("unbind = %d %q, want 204", unbind.Code, unbind.Body.String())
	}
	assertAdminError(t, serveRequest(t, handler, "/v1/admin/rbac/users?tenant_id=t2", token), http.StatusForbidden, "FORBIDDEN")
	var t2Bindings int
	if err := env.pool.QueryRow(context.Background(), `SELECT count(*) FROM `+rbacTestSchema+`.admin_user_roles WHERE tenant_id='t2' AND admin_user_id=1`).Scan(&t2Bindings); err != nil {
		t.Fatal(err)
	}
	if t2Bindings != 0 {
		t.Fatalf("t2 bindings after HTTP unbind = %d, want 0", t2Bindings)
	}
	for _, path := range []string{
		"/v1/admin/rbac/users?tenant_id=t1",
		"/v1/admin/rbac/roles?tenant_id=t2",
	} {
		raw := serveRequest(t, handler, path, token)
		for _, field := range []string{"password", "password_hash", "token"} {
			if strings.Contains(raw.Body.String(), field) {
				t.Fatalf("%s leaked sensitive field %q: %s", path, field, raw.Body.String())
			}
		}
	}
}

func TestRBACRoutesValidateRequestsAndHideCrossTenantRoles(t *testing.T) {
	env := setupRBACStore(t)
	grantAdminPermission(t, env, "rbac.view", "t1", "t2")
	grantAdminPermission(t, env, "rbac.manage", "t1", "t2")
	if _, err := env.pool.Exec(context.Background(), `INSERT INTO `+rbacTestSchema+`.admin_user_roles VALUES ('t2', 1, 2)`); err != nil {
		t.Fatal(err)
	}
	handler := authenticatedHandler(env.store)
	token := "Bearer " + adminTestToken
	for _, tc := range []struct {
		method string
		target string
		body   string
		status int
	}{
		{method: http.MethodGet, target: "/v1/admin/rbac/users", status: http.StatusBadRequest},
		{method: http.MethodGet, target: "/v1/admin/rbac/roles", status: http.StatusBadRequest},
		{method: http.MethodPost, target: "/v1/admin/rbac/users/nope/roles", body: `{"tenant_id":"t2","role_id":2}`, status: http.StatusBadRequest},
		{method: http.MethodPost, target: "/v1/admin/rbac/users/1/roles", body: ``, status: http.StatusBadRequest},
		{method: http.MethodPost, target: "/v1/admin/rbac/users/1/roles", body: `{`, status: http.StatusBadRequest},
		{method: http.MethodPost, target: "/v1/admin/rbac/users/1/roles", body: `{"tenant_id":"t2","role_id":2,"token":"secret"}`, status: http.StatusBadRequest},
		{method: http.MethodPost, target: "/v1/admin/rbac/users/1/roles", body: `{"tenant_id":"t2","role_id":2} {}`, status: http.StatusBadRequest},
		{method: http.MethodPost, target: "/v1/admin/rbac/users/1/roles", body: `{"tenant_id":"t2","role_id":0}`, status: http.StatusBadRequest},
		{method: http.MethodPost, target: "/v1/admin/rbac/users/1/roles", body: `{"tenant_id":"t2"}`, status: http.StatusBadRequest},
		{method: http.MethodPost, target: "/v1/admin/rbac/users/1/roles", body: `{"tenant_id":"t2","role_id":1}`, status: http.StatusNotFound},
		{method: http.MethodPost, target: "/v1/admin/rbac/users/99/roles", body: `{"tenant_id":"t2","role_id":2}`, status: http.StatusNotFound},
		{method: http.MethodDelete, target: "/v1/admin/rbac/users/1/roles/2", status: http.StatusBadRequest},
		{method: http.MethodDelete, target: "/v1/admin/rbac/users/nope/roles/2?tenant_id=t2", status: http.StatusBadRequest},
		{method: http.MethodDelete, target: "/v1/admin/rbac/users/1/roles/nope?tenant_id=t2", status: http.StatusBadRequest},
		{method: http.MethodDelete, target: "/v1/admin/rbac/users/1/roles/1?tenant_id=t2", status: http.StatusNotFound},
	} {
		rec := serveRBACRequest(t, handler, tc.method, tc.target, tc.body, token)
		if rec.Code != tc.status {
			t.Errorf("%s %s body=%q = %d %q, want %d", tc.method, tc.target, tc.body, rec.Code, rec.Body.String(), tc.status)
		}
		if !strings.Contains(rec.Body.String(), `"error"`) || strings.Contains(rec.Body.String(), "secret") {
			t.Errorf("invalid error response = %q", rec.Body.String())
		}
	}
}

func serveRBACRequest(t *testing.T, handler http.Handler, method, target, body, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", token)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestRBACResponsesContainOnlyPublicFields(t *testing.T) {
	env := setupRBACStore(t)
	handler := authenticatedHandler(env.store)
	for _, target := range []string{
		"/v1/admin/rbac/users?tenant_id=t1",
		"/v1/admin/rbac/roles?tenant_id=t1",
	} {
		rec := serveRequest(t, handler, target, "Bearer "+adminTestToken)
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode %s: %v", target, err)
		}
		if _, exists := payload["token"]; exists {
			t.Fatalf("%s response has token: %s", target, rec.Body.String())
		}
	}
}
