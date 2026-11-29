package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"bcgame/internal/admin"
	"bcgame/internal/draw"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/argon2"
)

func TestDrawVaultAdminRoutesDoNotLeakAndRequireIndependentPassword(t *testing.T) {
	ctx := context.Background()
	schema := fmt.Sprintf("w43_admin_draw_%d", os.Getpid())
	base, err := pgxpool.New(ctx, defaultDatabaseURL)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	if err := base.Ping(ctx); err != nil {
		base.Close()
		t.Fatalf("ping postgres: %v", err)
	}
	if _, err := base.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q;`, schema, schema)); err != nil {
		base.Close()
		t.Fatalf("reset schema: %v", err)
	}
	t.Cleanup(func() {
		if _, err := base.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE;`, schema)); err != nil {
			t.Errorf("drop schema: %v", err)
		}
		base.Close()
	})
	migration, err := os.ReadFile("../../db/game/migrations/010_draws.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	cfg, err := pgxpool.ParseConfig(defaultDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, string(migration)); err != nil {
		t.Fatalf("apply migration: %v", err)
	}
	store, err := draw.NewStore(pool, schema)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateDraw(ctx, draw.CreateDrawInput{
		ID: "draw-admin-1", TenantID: "t1", GameID: "dice", TableID: "table-1", PeriodNo: 1, RoundNo: 1,
		Result: "secret-result", BettingOpensAt: time.Now().Add(-time.Minute), BettingClosesAt: time.Now().Add(time.Minute), DrawAt: time.Now().Add(2 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	t.Setenv("DRAW_VAULT_PASSWORD", adminDrawVaultHash("vault-password"))
	handler, err := newDrawVaultHandler(pool, schema, "ops-7")
	if err != nil {
		t.Fatalf("newDrawVaultHandler: %v", err)
	}
	authenticated := admin.Authenticate(adminToken, "ops-7", handler)

	for _, target := range []string{"/v1/admin/draws?tenant_id=t1", "/v1/admin/draws/draw-admin-1?tenant_id=t1"} {
		rec := serveAdminDrawRequest(authenticated, http.MethodGet, target, "", "Bearer "+adminToken)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d; body=%s", target, rec.Code, rec.Body.String())
		}
		for _, forbidden := range []string{`"result"`, `"reveal"`, `"server_seed"`, `"nonce"`, "secret-result"} {
			if strings.Contains(rec.Body.String(), forbidden) {
				t.Fatalf("GET %s leaked %q: %s", target, forbidden, rec.Body.String())
			}
		}
	}

	wrong := serveAdminDrawRequest(authenticated, http.MethodPost, "/v1/admin/draws/draw-admin-1/vault-preview?tenant_id=t1",
		`{"password":"wrong","reason":"operational review"}`, "Bearer "+adminToken)
	if wrong.Code != http.StatusUnauthorized {
		t.Fatalf("wrong vault password status = %d; body=%s", wrong.Code, wrong.Body.String())
	}
	if strings.Contains(wrong.Body.String(), "secret-result") || strings.Contains(wrong.Body.String(), "server_seed") {
		t.Fatalf("failed vault response leaked result: %s", wrong.Body.String())
	}

	right := serveAdminDrawRequest(authenticated, http.MethodPost, "/v1/admin/draws/draw-admin-1/vault-preview?tenant_id=t1",
		`{"password":"vault-password","reason":"operational review"}`, "Bearer "+adminToken)
	if right.Code != http.StatusOK {
		t.Fatalf("vault preview status = %d; body=%s", right.Code, right.Body.String())
	}
	var preview struct {
		Result    string `json:"result"`
		Watermark struct {
			TTLSeconds int `json:"ttl_seconds"`
		} `json:"watermark"`
	}
	if err := json.Unmarshal(right.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.Result != "secret-result" || preview.Watermark.TTLSeconds != 60 {
		t.Fatalf("vault preview = %+v", preview)
	}

	emptyPassword := serveAdminDrawRequest(authenticated, http.MethodPost, "/v1/admin/draws/draw-admin-1/vault-preview?tenant_id=t1",
		`{"password":"","reason":"operational review"}`, "Bearer "+adminToken)
	if emptyPassword.Code != http.StatusBadRequest {
		t.Fatalf("empty password status = %d; body=%s", emptyPassword.Code, emptyPassword.Body.String())
	}
	emptyReason := serveAdminDrawRequest(authenticated, http.MethodPost, "/v1/admin/draws/draw-admin-1/vault-preview?tenant_id=t1",
		`{"password":"vault-password","reason":""}`, "Bearer "+adminToken)
	if emptyReason.Code != http.StatusBadRequest {
		t.Fatalf("empty reason status = %d; body=%s", emptyReason.Code, emptyReason.Body.String())
	}
	missingTenant := serveAdminDrawRequest(authenticated, http.MethodPost, "/v1/admin/draws/draw-admin-1/vault-preview",
		`{"password":"vault-password","reason":"operational review"}`, "Bearer "+adminToken)
	if missingTenant.Code != http.StatusBadRequest {
		t.Fatalf("missing tenant status = %d; body=%s", missingTenant.Code, missingTenant.Body.String())
	}
	var missingTenantAudits int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM draw_vault_audits WHERE outcome='invalid_request' AND tenant_id='' AND actor='ops-7'`).Scan(&missingTenantAudits); err != nil {
		t.Fatalf("read missing-tenant audit: %v", err)
	}
	if missingTenantAudits != 1 {
		t.Fatalf("missing-tenant audit count = %d, want 1", missingTenantAudits)
	}
	crossTenant := serveAdminDrawRequest(authenticated, http.MethodPost, "/v1/admin/draws/draw-admin-1/vault-preview?tenant_id=t2",
		`{"password":"vault-password","reason":"operational review"}`, "Bearer "+adminToken)
	if crossTenant.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant preview status = %d; body=%s", crossTenant.Code, crossTenant.Body.String())
	}
	missingDraw := serveAdminDrawRequest(authenticated, http.MethodPost, "/v1/admin/draws/missing/vault-preview?tenant_id=t1",
		`{"password":"vault-password","reason":"operational review"}`, "Bearer "+adminToken)
	if missingDraw.Code != http.StatusNotFound {
		t.Fatalf("missing draw preview status = %d; body=%s", missingDraw.Code, missingDraw.Body.String())
	}

	var auditTenant, auditOutcome, auditReason string
	if err := pool.QueryRow(ctx, `SELECT tenant_id, outcome, reason FROM draw_vault_audits WHERE outcome='invalid_password' ORDER BY id DESC LIMIT 1`).Scan(&auditTenant, &auditOutcome, &auditReason); err != nil {
		t.Fatalf("read empty-password audit: %v", err)
	}
	if auditTenant != "t1" || auditOutcome != "invalid_password" || auditReason != "operational review" {
		t.Fatalf("empty-password audit = (%q, %q, %q)", auditTenant, auditOutcome, auditReason)
	}
	if err := pool.QueryRow(ctx, `SELECT tenant_id, outcome, reason FROM draw_vault_audits WHERE outcome='invalid_request' AND tenant_id='t1' AND reason='' ORDER BY id DESC LIMIT 1`).Scan(&auditTenant, &auditOutcome, &auditReason); err != nil {
		t.Fatalf("read empty-reason audit: %v", err)
	}
	if auditTenant != "t1" || auditOutcome != "invalid_request" || auditReason != "" {
		t.Fatalf("empty-reason audit = (%q, %q, %q)", auditTenant, auditOutcome, auditReason)
	}
	var notFoundAudits int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM draw_vault_audits WHERE outcome='not_found' AND tenant_id IN ('t1','t2')`).Scan(&notFoundAudits); err != nil {
		t.Fatalf("read not-found audits: %v", err)
	}
	if notFoundAudits != 2 {
		t.Fatalf("not-found audit count = %d, want 2", notFoundAudits)
	}

	unauthorized := serveAdminDrawRequest(authenticated, http.MethodPost, "/v1/admin/draws/draw-admin-1/vault-preview?tenant_id=t1",
		`{"password":"vault-password","reason":"operational review"}`, "")
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("missing admin token status = %d", unauthorized.Code)
	}

	var actor, drawID, ip, reason string
	if err := pool.QueryRow(ctx, `SELECT actor, draw_id, ip, reason FROM draw_vault_audits WHERE outcome = 'success'`).Scan(&actor, &drawID, &ip, &reason); err != nil {
		t.Fatalf("read vault audit: %v", err)
	}
	if actor != "ops-7" || drawID != "draw-admin-1" || ip != "203.0.113.10" || reason != "operational review" {
		t.Fatalf("audit = (%q, %q, %q, %q)", actor, drawID, ip, reason)
	}
}

func serveAdminDrawRequest(handler http.Handler, method, target, body, authorization string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.RemoteAddr = "203.0.113.10:4321"
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func adminDrawVaultHash(password string) string {
	salt := []byte("admin-draw-salt")
	hash := argon2.IDKey([]byte(password), salt, 1, 1024, 1, 16)
	return fmt.Sprintf("$argon2id$v=%d$m=1024,t=1,p=1$%s$%s", argon2.Version,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(hash))
}
