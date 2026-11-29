package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"bcgame/internal/risk"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	riskHTTPRiskSchema   = "adm_w26_risk"
	riskHTTPAdminSchema  = "adm_w26_risk_admin"
	riskHTTPReportSchema = "adm_w26_risk_report"
)

func TestAdminRiskRuleLifecycle(t *testing.T) {
	clearAdminEnv(t)
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, defaultDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	for _, schema := range []string{riskHTTPRiskSchema, riskHTTPAdminSchema, riskHTTPReportSchema} {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q;`, schema, schema)); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, schema := range []string{riskHTTPRiskSchema, riskHTTPAdminSchema, riskHTTPReportSchema} {
			if _, err := pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE;`, schema)); err != nil {
				t.Errorf("drop schema %s: %v", schema, err)
			}
		}
	})
	for _, migration := range []struct{ schema, path string }{
		{riskHTTPRiskSchema, "../../db/risk/migrations/001_init.sql"},
		{riskHTTPRiskSchema, "../../db/risk/migrations/002_rule_soft_delete.sql"},
		{riskHTTPAdminSchema, "../../db/admin/migrations/001_rbac.sql"},
		{riskHTTPReportSchema, "../../db/report/migrations/001_admin_audit_logs.sql"},
	} {
		applyCommandMigration(t, migration.schema, migration.path)
	}
	execCommandSQL(t, riskHTTPAdminSchema, `
		INSERT INTO admin_users (id, username, status) OVERRIDING SYSTEM VALUE VALUES (1, 'risk-operator', 1);
		INSERT INTO roles (id, tenant_id, code, name) OVERRIDING SYSTEM VALUE VALUES
			(1, 't1', 'risk-manager', 'Risk Manager'),
			(2, 't2', 'risk-manager', 'Risk Manager');
		INSERT INTO admin_user_roles (tenant_id, admin_user_id, role_id) VALUES ('t1', 1, 1);`)
	cfg := serviceConfig{
		Version: 1, ListenAddress: "127.0.0.1:18080", AdminToken: adminToken, AdminActor: "risk-operator",
		DatabaseURL: defaultDatabaseURL,
		Schemas: schemaConfig{
			Deposit: "adm_w26_risk_deposit", Withdraw: "adm_w26_risk_withdraw", Recon: "adm_w26_risk_recon",
			Ledger: "adm_w26_risk_ledger", Game: "adm_w26_risk_game", Auth: "adm_w26_risk_auth",
			Risk: riskHTTPRiskSchema, Report: riskHTTPReportSchema, Admin: riskHTTPAdminSchema, Support: "adm_w26_risk_support",
		},
	}
	handler, err := newHandler(cfg, pool)
	if err != nil {
		t.Fatal(err)
	}
	if closer, ok := handler.(interface{ Close() error }); ok {
		t.Cleanup(func() { _ = closer.Close() })
	}
	token := "Bearer " + adminToken
	auditID := 0
	request := func(tc requestCase) *httptest.ResponseRecorder {
		t.Helper()
		auditID++
		rec := serveCommandRequest(t, handler, tc)
		if tc.wantStatus != 0 && rec.Code != tc.wantStatus {
			t.Fatalf("%s %s = %d, want %d; body=%s", tc.method, tc.target, rec.Code, tc.wantStatus, rec.Body.String())
		}
		var actor, method, path string
		var status int
		var params []byte
		if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT actor, method, path, status_code, params_summary FROM %q.admin_audit_logs WHERE id=$1`, riskHTTPReportSchema), auditID).
			Scan(&actor, &method, &path, &status, &params); err != nil {
			t.Fatalf("read audit %d: %v", auditID, err)
		}
		wantActor := tc.wantActor
		if wantActor == "" {
			wantActor = cfg.AdminActor
		}
		if actor != wantActor || method != tc.method || path != strings.SplitN(tc.target, "?", 2)[0] || status != rec.Code || !json.Valid(params) {
			t.Fatalf("audit = (%q,%q,%q,%d,%s), want actor=%q status=%d", actor, method, path, status, params, wantActor, rec.Code)
		}
		return rec
	}

	request(requestCase{method: http.MethodGet, target: "/v1/admin/risk/rules?tenant_id=t1", wantStatus: http.StatusUnauthorized, wantActor: "anonymous"})
	request(requestCase{method: http.MethodGet, target: "/v1/admin/risk/rules?tenant_id=t1", authorization: token, wantStatus: http.StatusForbidden})
	request(requestCase{
		method: http.MethodPost, target: "/v1/admin/risk/rules", authorization: token, wantStatus: http.StatusForbidden,
		body: `{"tenant_id":"t1","code":"denied","rule_type":"amount_limit","scene":"withdraw","threshold_minor":1000,"action":2}`,
	})
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		INSERT INTO %q.role_permissions (tenant_id, role_id, permission_code) VALUES
			('t1', 1, 'risk.rules.view'), ('t1', 1, 'risk.rules.manage'),
			('t2', 2, 'risk.rules.view'), ('t2', 2, 'risk.rules.manage');
		INSERT INTO %q.admin_user_roles (tenant_id, admin_user_id, role_id) VALUES ('t2', 1, 2);`, riskHTTPAdminSchema, riskHTTPAdminSchema)); err != nil {
		t.Fatal(err)
	}
	createdRec := request(requestCase{
		method: http.MethodPost, target: "/v1/admin/risk/rules", authorization: token, wantStatus: http.StatusCreated,
		body: `{"tenant_id":"t1","code":"amount-http","rule_type":"amount_limit","scene":"withdraw","threshold_minor":1000,"action":2,"score":20,"enabled":true}`,
	})
	var created risk.Rule
	decodeCommandJSON(t, createdRec, &created)
	if created.ID == 0 || created.TenantID != "t1" || created.Code != "amount-http" || created.ThresholdMinor == nil || *created.ThresholdMinor != 1000 {
		t.Fatalf("created rule = %+v", created)
	}
	var storedTenant string
	if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT tenant_id FROM %q.risk_rules WHERE id=$1`, riskHTTPRiskSchema), created.ID).Scan(&storedTenant); err != nil || storedTenant != "t1" {
		t.Fatalf("stored tenant = %q, %v", storedTenant, err)
	}

	listedRec := request(requestCase{method: http.MethodGet, target: "/v1/admin/risk/rules?tenant_id=t1&scene=withdraw", authorization: token, wantStatus: http.StatusOK})
	var listed []risk.Rule
	decodeCommandJSON(t, listedRec, &listed)
	if len(listed) != 1 || listed[0].ID != created.ID {
		t.Fatalf("listed rules = %+v", listed)
	}
	request(requestCase{method: http.MethodGet, target: "/v1/admin/risk/rules?tenant_id=t2", authorization: token, wantStatus: http.StatusOK})

	id := strconv.FormatInt(created.ID, 10)
	patchedRec := request(requestCase{
		method: http.MethodPatch, target: "/v1/admin/risk/rules/" + id + "?tenant_id=t1", authorization: token, wantStatus: http.StatusOK,
		body: `{"score":0,"enabled":false}`,
	})
	var patched risk.Rule
	decodeCommandJSON(t, patchedRec, &patched)
	if patched.Score != 0 || patched.Enabled || patched.ThresholdMinor == nil || *patched.ThresholdMinor != 1000 || patched.Code != created.Code {
		t.Fatalf("patched rule = %+v", patched)
	}
	for _, tc := range []requestCase{
		{method: http.MethodPatch, target: "/v1/admin/risk/rules/" + id + "?tenant_id=t2", body: `{"enabled":true}`, authorization: token, wantStatus: http.StatusNotFound},
		{method: http.MethodPatch, target: "/v1/admin/risk/rules/999999?tenant_id=t1", body: `{"enabled":true}`, authorization: token, wantStatus: http.StatusNotFound},
		{method: http.MethodPatch, target: "/v1/admin/risk/rules/" + id, body: `{"enabled":true}`, authorization: token, wantStatus: http.StatusBadRequest},
		{method: http.MethodPatch, target: "/v1/admin/risk/rules/not-an-id?tenant_id=t1", body: `{"enabled":true}`, authorization: token, wantStatus: http.StatusBadRequest},
		{method: http.MethodPatch, target: "/v1/admin/risk/rules/" + id + "?tenant_id=t1", body: `{"action":9}`, authorization: token, wantStatus: http.StatusBadRequest},
		{method: http.MethodPatch, target: "/v1/admin/risk/rules/" + id + "?tenant_id=t1", body: `{"threshold_minor":-1}`, authorization: token, wantStatus: http.StatusBadRequest},
		{method: http.MethodPatch, target: "/v1/admin/risk/rules/" + id + "?tenant_id=t1", body: `{"scene":""}`, authorization: token, wantStatus: http.StatusBadRequest},
		{method: http.MethodDelete, target: "/v1/admin/risk/rules/" + id + "?tenant_id=t2", authorization: token, wantStatus: http.StatusNotFound},
	} {
		rec := request(tc)
		var envelope struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
			RequestID string `json:"request_id"`
		}
		decodeCommandJSON(t, rec, &envelope)
		if envelope.Error.Code == "" || envelope.Error.Message == "" || envelope.RequestID == "" {
			t.Fatalf("invalid error envelope: %+v; body=%s", envelope, rec.Body.String())
		}
		if tc.wantStatus == http.StatusNotFound && envelope.Error.Code != "RULE_NOT_FOUND" {
			t.Fatalf("not-found code = %q", envelope.Error.Code)
		}
	}
	var persistedScene string
	var persistedScore int
	var persistedEnabled bool
	var persistedThreshold int64
	if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT scene, score, enabled, threshold_minor FROM %q.risk_rules WHERE id=$1`, riskHTTPRiskSchema), created.ID).
		Scan(&persistedScene, &persistedScore, &persistedEnabled, &persistedThreshold); err != nil {
		t.Fatal(err)
	}
	if persistedScene != "withdraw" || persistedScore != 0 || persistedEnabled || persistedThreshold != 1000 {
		t.Fatalf("invalid patches mutated rule: scene=%q score=%d enabled=%t threshold=%d", persistedScene, persistedScore, persistedEnabled, persistedThreshold)
	}
	var deletedAt *time.Time
	if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT deleted_at FROM %q.risk_rules WHERE id=$1`, riskHTTPRiskSchema), created.ID).Scan(&deletedAt); err != nil || deletedAt != nil {
		t.Fatalf("cross-tenant delete changed deleted_at: %v, %v", deletedAt, err)
	}

	deletedRec := request(requestCase{method: http.MethodDelete, target: "/v1/admin/risk/rules/" + id + "?tenant_id=t1", authorization: token, wantStatus: http.StatusOK})
	var deleted struct {
		Deleted bool `json:"deleted"`
	}
	decodeCommandJSON(t, deletedRec, &deleted)
	if !deleted.Deleted {
		t.Fatalf("delete response = %+v", deleted)
	}
	request(requestCase{method: http.MethodGet, target: "/v1/admin/risk/rules?tenant_id=t1", authorization: token, wantStatus: http.StatusOK})
	for _, tc := range []requestCase{
		{method: http.MethodPatch, target: "/v1/admin/risk/rules/" + id + "?tenant_id=t1", body: `{"enabled":true}`, authorization: token, wantStatus: http.StatusNotFound},
		{method: http.MethodDelete, target: "/v1/admin/risk/rules/" + id + "?tenant_id=t1", authorization: token, wantStatus: http.StatusNotFound},
	} {
		request(tc)
	}

	for _, body := range []string{
		`{"code":"missing-tenant","rule_type":"amount_limit","scene":"withdraw","threshold_minor":1,"action":2}`,
		`{"tenant_id":"t1","code":"omitted-scene","rule_type":"amount_limit","threshold_minor":1,"action":2}`,
		`{"tenant_id":"t1","code":"empty-scene","rule_type":"amount_limit","scene":"","threshold_minor":1,"action":2}`,
		`{"tenant_id":"t1","code":"bad-type","rule_type":"unknown","scene":"withdraw","threshold_minor":1,"action":2}`,
		`{"tenant_id":"t1","code":"bad-action","rule_type":"amount_limit","scene":"withdraw","threshold_minor":1,"action":9}`,
		`{"tenant_id":"t1","code":"bad-score","rule_type":"amount_limit","scene":"withdraw","threshold_minor":1,"action":2,"score":101}`,
		`{"tenant_id":"t1","code":"bad-threshold","rule_type":"amount_limit","scene":"withdraw","threshold_minor":-1,"action":2}`,
		`{"tenant_id":"t1","code":"bad-scene","rule_type":"amount_limit","scene":"login","threshold_minor":1,"action":2}`,
		`{"tenant_id":"t1","code":"bad-json","rule_type":`,
		`{"tenant_id":"t1","code":"trailing","rule_type":"amount_limit","scene":"withdraw","threshold_minor":1,"action":2} {}`,
		`{"tenant_id":"t1","code":"unknown-field","rule_type":"amount_limit","scene":"withdraw","threshold_minor":1,"action":2,"typo":true}`,
		`{"tenant_id":"t1","code":"client-actor","rule_type":"amount_limit","scene":"withdraw","threshold_minor":1,"action":2,"actor":"attacker"}`,
	} {
		request(requestCase{method: http.MethodPost, target: "/v1/admin/risk/rules", body: body, authorization: token, wantStatus: http.StatusBadRequest})
	}
	request(requestCase{
		method: http.MethodPost, target: "/v1/admin/risk/rules?tenant_id=t1", authorization: token, wantStatus: http.StatusCreated,
		body: `{"code":"query-tenant","rule_type":"amount_limit","scene":"withdraw","threshold_minor":1,"action":2}`,
	})
	request(requestCase{
		method: http.MethodPost, target: "/v1/admin/risk/rules?tenant_id=t1", authorization: token, wantStatus: http.StatusBadRequest,
		body: `{"tenant_id":"t2","code":"conflicting-tenant","rule_type":"amount_limit","scene":"withdraw","threshold_minor":1,"action":2}`,
	})
	var ruleCount int
	if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %q.risk_rules`, riskHTTPRiskSchema)).Scan(&ruleCount); err != nil {
		t.Fatal(err)
	}
	if ruleCount != 2 {
		t.Fatalf("authorized and invalid create requests persisted rules: count=%d, want 2", ruleCount)
	}
	request(requestCase{method: http.MethodGet, target: "/v1/admin/risk/rules", authorization: token, wantStatus: http.StatusBadRequest})
	request(requestCase{method: http.MethodGet, target: "/v1/admin/risk/rules?tenant_id=t1&scene=login", authorization: token, wantStatus: http.StatusBadRequest})

	if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP TABLE %q.risk_rules`, riskHTTPRiskSchema)); err != nil {
		t.Fatal(err)
	}
	request(requestCase{method: http.MethodGet, target: "/v1/admin/risk/rules?tenant_id=t1", authorization: token, wantStatus: http.StatusInternalServerError})

	cfg.Schemas.Risk = "bad-schema"
	if _, err := newHandler(cfg, pool); err == nil || !strings.HasPrefix(err.Error(), "admin:") {
		t.Fatalf("newHandler invalid risk schema error = %v", err)
	}
}
