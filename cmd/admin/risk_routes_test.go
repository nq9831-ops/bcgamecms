package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"bcgame/internal/admin"
	"bcgame/internal/risk"

	"github.com/jackc/pgx/v5/pgxpool"
)

const riskHTTPSchema = "adm_w26_risk_http"

func TestRiskRuleHTTPManagement(t *testing.T) {
	clearAdminEnv(t)
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, defaultDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q`, riskHTTPSchema, riskHTTPSchema)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE`, riskHTTPSchema))
	})
	for _, path := range []string{"../../db/risk/migrations/001_init.sql", "../../db/risk/migrations/002_rule_management.sql"} {
		applyCommandMigration(t, riskHTTPSchema, path)
	}
	riskPool := commandSchemaPool(t, riskHTTPSchema)
	mux := http.NewServeMux()
	registerRiskRoutes(mux, risk.NewStore(riskPool))
	handler := admin.Authenticate("superadmin", "risk-admin", mux)
	request := func(method, target, body, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	if rec := request(http.MethodGet, "/v1/admin/risk/rules?tenant_id=t1", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized=%d", rec.Code)
	}
	rec := request(http.MethodPost, "/v1/admin/risk/rules", `{"tenant_id":"t1","code":"large","rule_type":"amount_limit","scene":"deposit","threshold_minor":1000,"action":2,"score":10,"enabled":true,"operator_id":"attacker"}`, "superadmin")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create=%d %s", rec.Code, rec.Body.String())
	}
	var created risk.Rule
	decodeCommandJSON(t, rec, &created)
	if created.ID == 0 || created.TenantID != "t1" || created.Action != risk.Review {
		t.Fatalf("created=%+v", created)
	}
	rec = request(http.MethodGet, "/v1/admin/risk/rules?tenant_id=t1&scene=deposit", "", "superadmin")
	var rules []risk.Rule
	decodeCommandJSON(t, rec, &rules)
	if rec.Code != http.StatusOK || len(rules) != 1 || rules[0].ID != created.ID {
		t.Fatalf("list=%d %+v", rec.Code, rules)
	}
	rec = request(http.MethodGet, "/v1/admin/risk/rules?tenant_id=t2", "", "superadmin")
	rules = nil
	decodeCommandJSON(t, rec, &rules)
	if len(rules) != 0 {
		t.Fatalf("cross-tenant rules=%+v", rules)
	}
	rec = request(http.MethodPatch, fmt.Sprintf("/v1/admin/risk/rules/%d", created.ID), `{"tenant_id":"t1","code":"large","rule_type":"amount_limit","scene":"deposit","threshold_minor":2000,"action":3,"score":90,"enabled":true}`, "superadmin")
	var updated risk.Rule
	decodeCommandJSON(t, rec, &updated)
	if rec.Code != http.StatusOK || updated.ThresholdMinor == nil || *updated.ThresholdMinor != 2000 || updated.Action != risk.Deny {
		t.Fatalf("update=%d %+v", rec.Code, updated)
	}
	rec = request(http.MethodPatch, fmt.Sprintf("/v1/admin/risk/rules/%d/enabled", created.ID), `{"tenant_id":"t2","enabled":false}`, "superadmin")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant toggle=%d %s", rec.Code, rec.Body.String())
	}
	rec = request(http.MethodPatch, fmt.Sprintf("/v1/admin/risk/rules/%d/enabled", created.ID), `{"tenant_id":"t1","enabled":false}`, "superadmin")
	if rec.Code != http.StatusOK {
		t.Fatalf("toggle=%d %s", rec.Code, rec.Body.String())
	}
	rec = request(http.MethodDelete, fmt.Sprintf("/v1/admin/risk/rules/%d?tenant_id=t1", created.ID), "", "superadmin")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("soft delete=%d %s", rec.Code, rec.Body.String())
	}
	var enabled bool
	if err := riskPool.QueryRow(ctx, `SELECT enabled FROM risk_rules WHERE id=$1`, created.ID).Scan(&enabled); err != nil || enabled {
		t.Fatalf("enabled=%v err=%v", enabled, err)
	}
}

func TestRiskRuleHTTPValidationAndErrors(t *testing.T) {
	clearAdminEnv(t)
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, defaultDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q`, riskHTTPSchema, riskHTTPSchema)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE`, riskHTTPSchema))
	})
	for _, path := range []string{"../../db/risk/migrations/001_init.sql", "../../db/risk/migrations/002_rule_management.sql"} {
		applyCommandMigration(t, riskHTTPSchema, path)
	}
	mux := http.NewServeMux()
	registerRiskRoutes(mux, risk.NewStore(commandSchemaPool(t, riskHTTPSchema)))
	handler := admin.Authenticate("superadmin", "risk-admin", mux)
	request := func(method, target, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer superadmin")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	for _, tc := range []struct{ method, target, body string }{
		{http.MethodGet, "/v1/admin/risk/rules", ""},
		{http.MethodGet, "/v1/admin/risk/rules?tenant_id=t1&scene=login", ""},
		{http.MethodPost, "/v1/admin/risk/rules", `{}`},
		{http.MethodPost, "/v1/admin/risk/rules", `{"tenant_id":"t1","code":"bad","rule_type":"velocity","scene":"deposit","action":2}`},
		{http.MethodPatch, "/v1/admin/risk/rules/999", `{"tenant_id":"t1","code":"missing","rule_type":"amount_limit","scene":"deposit","threshold_minor":1,"action":1}`},
	} {
		rec := request(tc.method, tc.target, tc.body)
		if rec.Code != http.StatusBadRequest && rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s=%d %s", tc.method, tc.target, rec.Code, rec.Body.String())
		}
		var envelope map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil || envelope["error"] == nil || envelope["request_id"] == nil {
			t.Fatalf("invalid error envelope: %s", rec.Body.String())
		}
	}
}
