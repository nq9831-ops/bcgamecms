package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"bcgame/internal/admin"

	"github.com/jackc/pgx/v5/pgxpool"
)

func setupAuthorizeStore(t *testing.T) testEnv {
	t.Helper()
	env := setupRBACStore(t)
	execInSchema(t, authTestSchema, `
		INSERT INTO kyc_records
			(id, tenant_id, user_id, doc_type, doc_no_enc, doc_no_hash, name_enc, level, status)
		VALUES ('kyc-1', 't1', 'u1', 'id_card', '\x01', '\x01', '\x11', 1, 1);`)
	return env
}

func bootstrapStore(t *testing.T, env testEnv) *admin.Store {
	t.Helper()
	store, err := admin.NewStore(env.pool, admin.Config{
		DepositSchema: depositTestSchema, WithdrawSchema: withdrawTestSchema,
		GameSchema: gameTestSchema, AuthSchema: authTestSchema, AuditSchema: auditTestSchema,
	})
	if err != nil {
		t.Fatalf("NewStore bootstrap: %v", err)
	}
	return store
}

func grantAdminPermission(t *testing.T, env testEnv, permission string, tenants ...string) {
	t.Helper()
	for _, tenant := range tenants {
		if _, err := env.pool.Exec(context.Background(), `
			INSERT INTO `+rbacTestSchema+`.role_permissions (tenant_id, role_id, permission_code)
			SELECT $1, id, $2 FROM `+rbacTestSchema+`.roles WHERE tenant_id=$1
			ON CONFLICT DO NOTHING`, tenant, permission); err != nil {
			t.Fatalf("grant %s in %s: %v", permission, tenant, err)
		}
	}
}

func serveAuthorizeRequest(t *testing.T, handler http.Handler, method, target, body, authorization string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.RemoteAddr = "203.0.113.9:12345"
	req.Header.Set("User-Agent", "admin-test/1.0")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func assertAdminError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, status, rec.Body.String())
	}
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode error envelope: %v; body=%s", err, rec.Body.String())
	}
	if envelope.Error.Code != code || envelope.Error.Message == "" || envelope.RequestID == "" {
		t.Fatalf("error envelope = %+v; body=%s", envelope, rec.Body.String())
	}
	if rec.Header().Get("X-Request-Id") != envelope.RequestID {
		t.Fatalf("request id header = %q, envelope = %q", rec.Header().Get("X-Request-Id"), envelope.RequestID)
	}
}

func TestAuthorizeBootstrapModeAllowsActorWithoutAccount(t *testing.T) {
	env := setupAuthorizeStore(t)
	handler := bootstrapStore(t, env).NewHandler(adminTestToken, adminTestActor)
	rec := serveRequest(t, handler, "/v1/admin/diffs?tenant_id=t1", "Bearer "+adminTestToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("bootstrap diffs = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
}

func TestAuthorizeDatabaseAccountRequiresRoutePermission(t *testing.T) {
	env := setupAuthorizeStore(t)
	handler := authenticatedHandler(env.store)
	token := "Bearer " + adminTestToken
	if rec := serveRequest(t, handler, "/v1/admin/diffs?tenant_id=t1", token); rec.Code != http.StatusOK {
		t.Fatalf("allowed diffs = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	rec := serveRequest(t, handler, "/v1/admin/deposits?tenant_id=t1", token)
	assertAdminError(t, rec, http.StatusForbidden, "FORBIDDEN")
}

func TestAuthorizeDatabaseAccountIsTenantScoped(t *testing.T) {
	env := setupAuthorizeStore(t)
	rec := serveRequest(t, authenticatedHandler(env.store), "/v1/admin/diffs?tenant_id=t2", "Bearer "+adminTestToken)
	assertAdminError(t, rec, http.StatusForbidden, "FORBIDDEN")
}

func TestAuthorizeDisabledAccountIsForbidden(t *testing.T) {
	env := setupAuthorizeStore(t)
	if _, err := env.pool.Exec(context.Background(), `UPDATE `+rbacTestSchema+`.admin_users SET status=2 WHERE username=$1`, adminTestActor); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"/v1/admin/diffs?tenant_id=t1", "/v1/admin/rbac/permissions"} {
		rec := serveRequest(t, authenticatedHandler(env.store), target, "Bearer "+adminTestToken)
		assertAdminError(t, rec, http.StatusForbidden, "FORBIDDEN")
	}
}

func TestAuthorizeRequiresBearerToken(t *testing.T) {
	env := setupAuthorizeStore(t)
	rec := serveRequest(t, authenticatedHandler(env.store), "/v1/admin/diffs?tenant_id=t1", "")
	assertAdminError(t, rec, http.StatusUnauthorized, "UNAUTHORIZED")
	if rec.Header().Get("WWW-Authenticate") != "Bearer" {
		t.Fatalf("WWW-Authenticate = %q, want Bearer", rec.Header().Get("WWW-Authenticate"))
	}
}

func TestAuthorizeForbiddenEnvelopeAndAudit(t *testing.T) {
	env := setupAuthorizeStore(t)
	rec := serveRequest(t, authenticatedHandler(env.store), "/v1/admin/deposits?tenant_id=t1", "Bearer "+adminTestToken)
	assertAdminError(t, rec, http.StatusForbidden, "FORBIDDEN")
	var actor string
	var status int
	if err := env.pool.QueryRow(context.Background(), `SELECT actor, status_code FROM `+auditTestSchema+`.admin_audit_logs`).Scan(&actor, &status); err != nil {
		t.Fatalf("read denied audit row: %v", err)
	}
	if actor != adminTestActor || status != http.StatusForbidden {
		t.Fatalf("denied audit actor=%q status=%d, want %q/403", actor, status, adminTestActor)
	}
}

func TestAuthorizeTenantSourcesAndBodyRestoration(t *testing.T) {
	env := setupAuthorizeStore(t)
	grantAdminPermission(t, env, "rbac.manage", "t2")
	grantAdminPermission(t, env, "reports.manage", "t2")
	if _, err := env.pool.Exec(context.Background(), `INSERT INTO `+rbacTestSchema+`.admin_user_roles VALUES ('t2', 1, 2)`); err != nil {
		t.Fatal(err)
	}
	// Use the real RBAC bind route to prove JSON parsing and restoration
	// without mutating a conflicting role.
	bodyHandler := authenticatedHandler(env.store)
	rec := serveAuthorizeRequest(t, bodyHandler, http.MethodPost, "/v1/admin/rbac/users/1/roles", `{"tenant_id":"t2","role_id":2}`, "Bearer "+adminTestToken)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("JSON tenant bind = %d, want 204; body=%s", rec.Code, rec.Body.String())
	}
	// Conflicting query and JSON tenants must be rejected before authorization
	// or the downstream mutation.
	rec = serveAuthorizeRequest(t, bodyHandler, http.MethodPost, "/v1/admin/rbac/users/1/roles?tenant_id=t1", `{"tenant_id":"t2","role_id":2}`, "Bearer "+adminTestToken)
	assertAdminError(t, rec, http.StatusBadRequest, "INVALID_REQUEST")

	// Multipart parsing must preserve both the form and body for the downstream handler.
	multipartHandler := env.store.NewHandler(adminTestToken, adminTestActor, func(mux *http.ServeMux) {
		mux.HandleFunc("POST /v1/admin/recon/batches/import", func(w http.ResponseWriter, r *http.Request) {
			if got := r.FormValue("tenant_id"); got != "t2" {
				t.Errorf("multipart tenant = %q, want t2", got)
			}
			data, err := io.ReadAll(r.Body)
			if err != nil || !bytes.Contains(data, []byte("name=\"tenant_id\"")) {
				t.Errorf("multipart body not restored: err=%v data=%q", err, data)
			}
			w.WriteHeader(http.StatusNoContent)
		})
	})
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	if err := writer.WriteField("tenant_id", "t2"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/admin/recon/batches/import", bytes.NewReader(form.Bytes()))
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+adminTestToken)
	multipartRec := httptest.NewRecorder()
	multipartHandler.ServeHTTP(multipartRec, req)
	if multipartRec.Code != http.StatusNoContent {
		t.Fatalf("multipart tenant = %d, want 204; body=%s", multipartRec.Code, multipartRec.Body.String())
	}
}

func TestAuthorizeRejectsConflictingQueryAndJSONTenantBeforeMutation(t *testing.T) {
	env := setupAuthorizeStore(t)
	grantAdminPermission(t, env, "rbac.manage", "t1")
	rec := serveAuthorizeRequest(t, authenticatedHandler(env.store), http.MethodPost,
		"/v1/admin/rbac/users/1/roles?tenant_id=t1", `{"tenant_id":"t2","role_id":2}`, "Bearer "+adminTestToken)
	assertAdminError(t, rec, http.StatusBadRequest, "INVALID_REQUEST")
	var bindings int
	if err := env.pool.QueryRow(context.Background(), `SELECT count(*) FROM `+rbacTestSchema+`.admin_user_roles WHERE tenant_id='t2' AND admin_user_id=1`).Scan(&bindings); err != nil {
		t.Fatal(err)
	}
	if bindings != 0 {
		t.Fatalf("conflicting request created %d t2 bindings, want 0", bindings)
	}
}

func TestAuthorizeRejectsConflictingQueryAndMultipartTenant(t *testing.T) {
	env := setupAuthorizeStore(t)
	grantAdminPermission(t, env, "reports.manage", "t1")
	called := false
	handler := env.store.NewHandler(adminTestToken, adminTestActor, func(mux *http.ServeMux) {
		mux.HandleFunc("POST /v1/admin/recon/batches/import", func(w http.ResponseWriter, r *http.Request) {
			called = true
			w.WriteHeader(http.StatusNoContent)
		})
	})
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	if err := writer.WriteField("tenant_id", "t2"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/admin/recon/batches/import?tenant_id=t1", bytes.NewReader(form.Bytes()))
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+adminTestToken)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	assertAdminError(t, rec, http.StatusBadRequest, "INVALID_REQUEST")
	if called {
		t.Fatal("conflicting multipart request reached the downstream handler")
	}
}

func TestAuthorizeKYCLookupDatabaseErrorReturnsInternalError(t *testing.T) {
	env := setupAuthorizeStore(t)
	if _, err := env.pool.Exec(context.Background(), `DROP TABLE `+authTestSchema+`.kyc_records CASCADE`); err != nil {
		t.Fatal(err)
	}
	rec := serveAuthorizeRequest(t, authenticatedHandler(env.store), http.MethodPost,
		"/v1/admin/kyc/kyc-1/approve", "", "Bearer "+adminTestToken)
	assertAdminError(t, rec, http.StatusInternalServerError, "INTERNAL_ERROR")
}

func TestAuthorizeDisabledAccountPrecedesTenantParsingAndKYCLookup(t *testing.T) {
	env := setupAuthorizeStore(t)
	if _, err := env.pool.Exec(context.Background(), `UPDATE `+rbacTestSchema+`.admin_users SET status=2 WHERE username=$1`, adminTestActor); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(context.Background(), `DROP TABLE `+authTestSchema+`.kyc_records CASCADE`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method string
		target string
		body   string
	}{
		{method: http.MethodGet, target: "/v1/admin/diffs"},
		{method: http.MethodPost, target: "/v1/admin/rbac/users/1/roles", body: `{"tenant_id":`},
		{method: http.MethodPost, target: "/v1/admin/kyc/kyc-1/approve"},
	} {
		rec := serveAuthorizeRequest(t, authenticatedHandler(env.store), tc.method, tc.target, tc.body, "Bearer "+adminTestToken)
		assertAdminError(t, rec, http.StatusForbidden, "FORBIDDEN")
	}
}

func TestAuthorizeKYCRecordTenantFallback(t *testing.T) {
	env := setupAuthorizeStore(t)
	grantAdminPermission(t, env, "kyc.review", "t1")
	handler := env.store.NewHandler(adminTestToken, adminTestActor, func(mux *http.ServeMux) {
		mux.HandleFunc("POST /v1/admin/kyc/{id}/approve", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})
	})
	rec := serveAuthorizeRequest(t, handler, http.MethodPost, "/v1/admin/kyc/kyc-1/approve", "", "Bearer "+adminTestToken)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("KYC record tenant = %d, want 204; body=%s", rec.Code, rec.Body.String())
	}
}

func TestAuthorizeUnknownRoutesRequireBootstrapSuperadmin(t *testing.T) {
	env := setupAuthorizeStore(t)
	extra := func(mux *http.ServeMux) {
		mux.HandleFunc("GET /v1/admin/unknown", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})
	}
	if rec := serveRequest(t, env.store.NewHandler(adminTestToken, adminTestActor, extra), "/v1/admin/unknown", "Bearer "+adminTestToken); rec.Code != http.StatusForbidden {
		t.Fatalf("DB-backed unknown route = %d, want 403; body=%s", rec.Code, rec.Body.String())
	}
	if rec := serveRequest(t, bootstrapStore(t, env).NewHandler(adminTestToken, adminTestActor, extra), "/v1/admin/unknown", "Bearer "+adminTestToken); rec.Code != http.StatusNoContent {
		t.Fatalf("bootstrap unknown route = %d, want 204; body=%s", rec.Code, rec.Body.String())
	}
}

func TestAuthorizeGlobalRoutesUseAnyTenantBinding(t *testing.T) {
	env := setupAuthorizeStore(t)
	grantAdminPermission(t, env, "reports.view", "t2")
	if _, err := env.pool.Exec(context.Background(), `INSERT INTO `+rbacTestSchema+`.admin_user_roles VALUES ('t2', 1, 2)`); err != nil {
		t.Fatal(err)
	}
	handler := env.store.NewHandler(adminTestToken, adminTestActor, func(mux *http.ServeMux) {
		mux.HandleFunc("GET /v1/admin/metrics", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})
	})
	rec := serveRequest(t, handler, "/v1/admin/metrics", "Bearer "+adminTestToken)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("global metrics with t2 permission = %d, want 204; body=%s", rec.Code, rec.Body.String())
	}
}

func TestAuthorizeDatabaseErrorsReturnInternalError(t *testing.T) {
	env := setupAuthorizeStore(t)
	if _, err := env.pool.Exec(context.Background(), `DROP TABLE `+rbacTestSchema+`.admin_users CASCADE`); err != nil {
		t.Fatal(err)
	}
	rec := serveRequest(t, authenticatedHandler(env.store), "/v1/admin/diffs?tenant_id=t1", "Bearer "+adminTestToken)
	assertAdminError(t, rec, http.StatusInternalServerError, "INTERNAL_ERROR")
}

func TestAuthorizeConfiguredSchemaAllowsMissingAccount(t *testing.T) {
	env := setupAuthorizeStore(t)
	handler := env.store.NewHandler(adminTestToken, "bootstrap-actor")
	rec := serveRequest(t, handler, "/v1/admin/diffs?tenant_id=t1", "Bearer "+adminTestToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("missing DB account = %d, want bootstrap 200; body=%s", rec.Code, rec.Body.String())
	}
}

func TestAuthorizeRejectsOversizedJSONBeforeHandler(t *testing.T) {
	env := setupAuthorizeStore(t)
	body := fmt.Sprintf(`{"tenant_id":"t1","padding":%q}`, strings.Repeat("x", 2<<20))
	rec := serveAuthorizeRequest(t, authenticatedHandler(env.store), http.MethodPost, "/v1/admin/rbac/users/1/roles", body, "Bearer "+adminTestToken)
	assertAdminError(t, rec, http.StatusBadRequest, "INVALID_REQUEST")
}

func TestAuthorizeDirectMiddleware(t *testing.T) {
	env := setupAuthorizeStore(t)
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true })
	handler := admin.Authenticate(adminTestToken, adminTestActor, env.store.Authorize("diffs.view")(next))
	rec := serveRequest(t, handler, "/anything?tenant_id=t1", "Bearer "+adminTestToken)
	if rec.Code != http.StatusOK || !called {
		t.Fatalf("direct Authorize status=%d called=%v", rec.Code, called)
	}
}

func TestAuthorizeUsesIsolatedSchema(t *testing.T) {
	setupAuthorizeStore(t)
	cfg, err := pgxpool.ParseConfig(adminTestDSN)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = "public"
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	store, err := admin.NewStore(pool, admin.Config{
		DepositSchema: depositTestSchema, WithdrawSchema: withdrawTestSchema,
		GameSchema: gameTestSchema, AuthSchema: authTestSchema, AuditSchema: auditTestSchema,
		AdminSchema: rbacTestSchema,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := serveRequest(t, store.NewHandler(adminTestToken, adminTestActor), "/v1/admin/diffs?tenant_id=t1", "Bearer "+adminTestToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("isolated RBAC schema status=%d body=%s", rec.Code, rec.Body.String())
	}
}
