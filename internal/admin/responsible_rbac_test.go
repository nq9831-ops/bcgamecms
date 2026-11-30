package admin_test

import (
	"context"
	"net/http"
	"testing"
)

func TestRGPermissionsMigrationSeedsCodes(t *testing.T) {
	env := setupRBACSchema(t)
	applyMigration(t, rbacTestSchema, "../../db/admin/migrations/004_rg_permissions.sql")
	// Replaying the migration must stay idempotent.
	applyMigration(t, rbacTestSchema, "../../db/admin/migrations/004_rg_permissions.sql")
	for _, code := range []string{"rg.view", "rg.manage"} {
		var count int
		if err := env.pool.QueryRow(context.Background(),
			`SELECT count(*) FROM `+rbacTestSchema+`.permissions WHERE code=$1`, code).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", code, err)
		}
		if count != 1 {
			t.Fatalf("permission %s count = %d, want 1", code, count)
		}
	}
}

func TestAdminResponsibleRBACMatrix(t *testing.T) {
	env := setupRBACStore(t)
	applyMigration(t, rbacTestSchema, "../../db/admin/migrations/004_rg_permissions.sql")
	fake := &fakeResponsible{}
	handler := env.store.WithResponsible(fake).NewHandler(adminTestToken, adminTestActor)
	token := "Bearer " + adminTestToken
	limitBody := `{"tenant_id":"t1","kind":1,"period":1,"value":1000}`
	coolingBody := `{"tenant_id":"t1","duration":"24h","reason":"risk"}`

	// Without an rg permission every route is forbidden.
	assertAdminError(t, serveAuthorizeRequest(t, handler, http.MethodGet, "/v1/admin/rg/users/u1?tenant_id=t1", "", token),
		http.StatusForbidden, "FORBIDDEN")
	assertAdminError(t, serveAuthorizeRequest(t, handler, http.MethodPost, "/v1/admin/rg/users/u1/limits", limitBody, token),
		http.StatusForbidden, "FORBIDDEN")
	assertAdminError(t, serveAuthorizeRequest(t, handler, http.MethodPost, "/v1/admin/rg/users/u1/cooling-off", coolingBody, token),
		http.StatusForbidden, "FORBIDDEN")

	// rg.view opens only the read, and only in the granted tenant.
	grantAdminPermission(t, env, "rg.view", "t1")
	if rec := serveAuthorizeRequest(t, handler, http.MethodGet, "/v1/admin/rg/users/u1?tenant_id=t1", "", token); rec.Code != http.StatusOK {
		t.Fatalf("rg.view GET = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	assertAdminError(t, serveAuthorizeRequest(t, handler, http.MethodGet, "/v1/admin/rg/users/u1?tenant_id=t2", "", token),
		http.StatusForbidden, "FORBIDDEN")
	assertAdminError(t, serveAuthorizeRequest(t, handler, http.MethodPost, "/v1/admin/rg/users/u1/limits", limitBody, token),
		http.StatusForbidden, "FORBIDDEN")

	// rg.manage opens both writes; the tenant may ride in the body alone.
	grantAdminPermission(t, env, "rg.manage", "t1")
	if rec := serveAuthorizeRequest(t, handler, http.MethodPost, "/v1/admin/rg/users/u1/limits", limitBody, token); rec.Code != http.StatusOK {
		t.Fatalf("rg.manage limits = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if rec := serveAuthorizeRequest(t, handler, http.MethodPost, "/v1/admin/rg/users/u1/cooling-off", coolingBody, token); rec.Code != http.StatusOK {
		t.Fatalf("rg.manage cooling = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	assertAdminError(t, serveAuthorizeRequest(t, handler, http.MethodPost, "/v1/admin/rg/users/u1/limits",
		`{"tenant_id":"t2","kind":1,"period":1,"value":1000}`, token), http.StatusForbidden, "FORBIDDEN")
	// Conflicting query and body tenants are rejected before authorization.
	assertAdminError(t, serveAuthorizeRequest(t, handler, http.MethodPost, "/v1/admin/rg/users/u1/limits?tenant_id=t1",
		`{"tenant_id":"t2","kind":1,"period":1,"value":1000}`, token), http.StatusBadRequest, "INVALID_REQUEST")

	if fake.limitCalls != 1 || fake.coolingCalls != 1 {
		t.Fatalf("service calls = limit %d cooling %d, want 1 and 1", fake.limitCalls, fake.coolingCalls)
	}
}
