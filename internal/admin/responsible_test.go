package admin_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"bcgame/internal/admin"
	"bcgame/internal/responsible"
)

// fakeResponsible records every admin call so tests can assert the actor,
// tenant and client IP reach the service layer.
var _ admin.ResponsibleService = (*fakeResponsible)(nil)

type fakeResponsible struct {
	status       responsible.Status
	limitCalls   int
	coolingCalls int
	err          error

	statusTenant, statusUser, statusCurrency string
	limitTenant, limitUser, limitCurrency    string
	limitKind                                responsible.Kind
	limitPeriod                              responsible.Period
	limitValue                               *int64
	limitActor, limitIP                      string
	coolingTenant, coolingUser               string
	coolingDuration                          time.Duration
	coolingReason, coolingActor, coolingIP   string
}

func (f *fakeResponsible) AdminStatus(_ context.Context, tenantID, userID, currency string) (responsible.Status, error) {
	f.statusTenant, f.statusUser, f.statusCurrency = tenantID, userID, currency
	return f.status, f.err
}

func (f *fakeResponsible) AdminSetLimit(_ context.Context, tenantID, userID, currency string, kind responsible.Kind, period responsible.Period, value *int64, actor, ip string) error {
	f.limitCalls++
	f.limitTenant, f.limitUser, f.limitCurrency = tenantID, userID, currency
	f.limitKind, f.limitPeriod, f.limitValue = kind, period, value
	f.limitActor, f.limitIP = actor, ip
	return f.err
}

func (f *fakeResponsible) AdminForceCoolingOff(_ context.Context, tenantID, userID string, duration time.Duration, reason, actor, ip string) (responsible.Restriction, error) {
	f.coolingCalls++
	f.coolingTenant, f.coolingUser = tenantID, userID
	f.coolingDuration, f.coolingReason = duration, reason
	f.coolingActor, f.coolingIP = actor, ip
	return responsible.Restriction{ID: "r1", Kind: responsible.RestrictionCooling}, f.err
}

func TestAdminResponsibleEndpoints(t *testing.T) {
	env := setupAdmin(t)
	fake := &fakeResponsible{status: responsible.Status{Currency: "CNY"}}
	handler := env.store.WithResponsible(fake).NewHandler(adminTestToken, adminTestActor)
	token := "Bearer " + adminTestToken

	resp := serveAuthorizeRequest(t, handler, http.MethodGet, "/v1/admin/rg/users/u1?tenant_id=t1", "", token)
	if resp.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
	}
	var status responsible.Status
	if err := json.Unmarshal(resp.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode status: %v; body=%s", err, resp.Body.String())
	}
	if status.Currency != "CNY" {
		t.Fatalf("status currency = %q, want CNY", status.Currency)
	}
	if fake.statusTenant != "t1" || fake.statusUser != "u1" || fake.statusCurrency != "CNY" {
		t.Fatalf("AdminStatus args = (%q, %q, %q), want (t1, u1, CNY)",
			fake.statusTenant, fake.statusUser, fake.statusCurrency)
	}

	resp = serveAuthorizeRequest(t, handler, http.MethodPost, "/v1/admin/rg/users/u1/limits",
		`{"tenant_id":"t1","currency":"CNY","kind":1,"period":1,"value":100000}`, token)
	if resp.Code != http.StatusOK || fake.limitCalls != 1 {
		t.Fatalf("set limit=%d calls=%d body=%s", resp.Code, fake.limitCalls, resp.Body.String())
	}
	if fake.limitTenant != "t1" || fake.limitUser != "u1" || fake.limitCurrency != "CNY" ||
		fake.limitKind != responsible.KindDeposit || fake.limitPeriod != responsible.PeriodDay ||
		fake.limitValue == nil || *fake.limitValue != 100000 {
		t.Fatalf("AdminSetLimit args = (%q, %q, %q, %d, %d, %v)",
			fake.limitTenant, fake.limitUser, fake.limitCurrency, fake.limitKind, fake.limitPeriod, fake.limitValue)
	}
	if fake.limitActor != adminTestActor || fake.limitIP != "203.0.113.9" {
		t.Fatalf("AdminSetLimit audit args = (%q, %q), want (%q, 203.0.113.9)",
			fake.limitActor, fake.limitIP, adminTestActor)
	}

	resp = serveAuthorizeRequest(t, handler, http.MethodPost, "/v1/admin/rg/users/u1/cooling-off",
		`{"tenant_id":"t1","duration":"24h","reason":"risk"}`, token)
	if resp.Code != http.StatusOK || fake.coolingCalls != 1 {
		t.Fatalf("cooling=%d calls=%d body=%s", resp.Code, fake.coolingCalls, resp.Body.String())
	}
	if fake.coolingTenant != "t1" || fake.coolingUser != "u1" || fake.coolingDuration != 24*time.Hour ||
		fake.coolingReason != "risk" {
		t.Fatalf("AdminForceCoolingOff args = (%q, %q, %s, %q)",
			fake.coolingTenant, fake.coolingUser, fake.coolingDuration, fake.coolingReason)
	}
	if fake.coolingActor != adminTestActor || fake.coolingIP != "203.0.113.9" {
		t.Fatalf("AdminForceCoolingOff audit args = (%q, %q), want (%q, 203.0.113.9)",
			fake.coolingActor, fake.coolingIP, adminTestActor)
	}
	var restriction responsible.Restriction
	if err := json.Unmarshal(resp.Body.Bytes(), &restriction); err != nil {
		t.Fatalf("decode restriction: %v; body=%s", err, resp.Body.String())
	}
	if restriction.ID != "r1" || restriction.Kind != responsible.RestrictionCooling {
		t.Fatalf("restriction = %+v, want r1 cooling", restriction)
	}

	// Every RG request is audited with the token actor, tenant and client IP.
	rows, err := env.pool.Query(context.Background(), `
		SELECT actor, ip, params_summary FROM adm_admin_report.admin_audit_logs ORDER BY id`)
	if err != nil {
		t.Fatalf("query audit logs: %v", err)
	}
	defer rows.Close()
	var audited int
	for rows.Next() {
		var actor, ip string
		var params []byte
		if err := rows.Scan(&actor, &ip, &params); err != nil {
			t.Fatalf("scan audit log: %v", err)
		}
		if actor != adminTestActor || ip != "203.0.113.9" {
			t.Fatalf("audit row = (%q, %q), want (%q, 203.0.113.9)", actor, ip, adminTestActor)
		}
		if !strings.Contains(string(params), `"t1"`) {
			t.Fatalf("audit params missing tenant t1: %s", params)
		}
		audited++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate audit logs: %v", err)
	}
	if audited != 3 {
		t.Fatalf("audit row count = %d, want 3", audited)
	}
}

func TestAdminResponsibleCurrencyDefaultsToCNY(t *testing.T) {
	env := setupAdmin(t)
	fake := &fakeResponsible{status: responsible.Status{Currency: "CNY"}}
	handler := env.store.WithResponsible(fake).NewHandler(adminTestToken, adminTestActor)
	token := "Bearer " + adminTestToken

	resp := serveAuthorizeRequest(t, handler, http.MethodGet, "/v1/admin/rg/users/u1?tenant_id=t1", "", token)
	if resp.Code != http.StatusOK || fake.statusCurrency != "CNY" {
		t.Fatalf("status=%d currency=%q, want 200 and CNY", resp.Code, fake.statusCurrency)
	}
	resp = serveAuthorizeRequest(t, handler, http.MethodPost, "/v1/admin/rg/users/u1/limits",
		`{"tenant_id":"t1","kind":1,"period":1,"value":100000}`, token)
	if resp.Code != http.StatusOK || fake.limitCurrency != "CNY" {
		t.Fatalf("set limit=%d currency=%q, want 200 and CNY; body=%s", resp.Code, fake.limitCurrency, resp.Body.String())
	}
	resp = serveAuthorizeRequest(t, handler, http.MethodGet, "/v1/admin/rg/users/u1?tenant_id=t1&currency=USDT", "", token)
	if resp.Code != http.StatusOK || fake.statusCurrency != "USDT" {
		t.Fatalf("explicit currency=%q, want USDT", fake.statusCurrency)
	}
}

func TestAdminResponsibleLimitRemovalPassesNil(t *testing.T) {
	env := setupAdmin(t)
	fake := &fakeResponsible{}
	handler := env.store.WithResponsible(fake).NewHandler(adminTestToken, adminTestActor)
	resp := serveAuthorizeRequest(t, handler, http.MethodPost, "/v1/admin/rg/users/u1/limits",
		`{"tenant_id":"t1","kind":1,"period":1,"value":null}`, "Bearer "+adminTestToken)
	if resp.Code != http.StatusOK || fake.limitCalls != 1 || fake.limitValue != nil {
		t.Fatalf("removal=%d calls=%d value=%v, want 200, 1 call and nil value; body=%s",
			resp.Code, fake.limitCalls, fake.limitValue, resp.Body.String())
	}
}

func TestAdminResponsibleUnavailable(t *testing.T) {
	env := setupAdmin(t)
	handler := env.store.NewHandler(adminTestToken, adminTestActor)
	token := "Bearer " + adminTestToken
	for _, tc := range []struct{ method, target, body string }{
		{http.MethodGet, "/v1/admin/rg/users/u1?tenant_id=t1", ""},
		{http.MethodPost, "/v1/admin/rg/users/u1/limits", `{"tenant_id":"t1","kind":1,"period":1,"value":1}`},
		{http.MethodPost, "/v1/admin/rg/users/u1/cooling-off", `{"tenant_id":"t1","duration":"24h","reason":"risk"}`},
	} {
		rec := serveAuthorizeRequest(t, handler, tc.method, tc.target, tc.body, token)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s status = %d, want 503; body=%s", tc.method, tc.target, rec.Code, rec.Body.String())
		}
	}
}

func TestAdminResponsibleConflictMapsTo409(t *testing.T) {
	env := setupAdmin(t)
	fake := &fakeResponsible{err: &responsible.Violation{
		Code: "RG_RESTRICTION_ACTIVE", HTTPStatus: http.StatusConflict,
		Detail: "user is self-excluded; limits cannot be changed",
	}}
	handler := env.store.WithResponsible(fake).NewHandler(adminTestToken, adminTestActor)
	token := "Bearer " + adminTestToken
	rec := serveAuthorizeRequest(t, handler, http.MethodPost, "/v1/admin/rg/users/u1/limits",
		`{"tenant_id":"t1","kind":1,"period":1,"value":1}`, token)
	assertAdminError(t, rec, http.StatusConflict, "RG_RESTRICTION_ACTIVE")
	rec = serveAuthorizeRequest(t, handler, http.MethodPost, "/v1/admin/rg/users/u1/cooling-off",
		`{"tenant_id":"t1","duration":"24h","reason":"risk"}`, token)
	assertAdminError(t, rec, http.StatusConflict, "RG_RESTRICTION_ACTIVE")
}

// TestAdminResponsibleRelaxForbiddenMapsTo409 pins the tightened operator
// limit policy: the service-level violation reaches the admin envelope with
// its stable code so the console can map it onto neutral copy.
func TestAdminResponsibleRelaxForbiddenMapsTo409(t *testing.T) {
	env := setupAdmin(t)
	fake := &fakeResponsible{err: &responsible.Violation{
		Code: "RG_ADMIN_RELAX_FORBIDDEN", HTTPStatus: http.StatusConflict,
		Detail: "an operator can only add or lower a limit",
	}}
	handler := env.store.WithResponsible(fake).NewHandler(adminTestToken, adminTestActor)
	rec := serveAuthorizeRequest(t, handler, http.MethodPost, "/v1/admin/rg/users/u1/limits",
		`{"tenant_id":"t1","kind":1,"period":1,"value":2}`, "Bearer "+adminTestToken)
	assertAdminError(t, rec, http.StatusConflict, "RG_ADMIN_RELAX_FORBIDDEN")
}

func TestAdminResponsibleInvalidRequests(t *testing.T) {
	env := setupAdmin(t)
	fake := &fakeResponsible{}
	handler := env.store.WithResponsible(fake).NewHandler(adminTestToken, adminTestActor)
	token := "Bearer " + adminTestToken
	cases := []struct {
		name       string
		method     string
		target     string
		body       string
		wantStatus int
		wantCode   string
	}{
		{"status missing tenant", http.MethodGet, "/v1/admin/rg/users/u1", "", http.StatusBadRequest, "INVALID_REQUEST"},
		{"limit missing tenant", http.MethodPost, "/v1/admin/rg/users/u1/limits", `{"kind":1,"period":1,"value":1}`, http.StatusBadRequest, "INVALID_REQUEST"},
		{"limit missing kind", http.MethodPost, "/v1/admin/rg/users/u1/limits", `{"tenant_id":"t1","period":1,"value":1}`, http.StatusBadRequest, "RG_INVALID_REQUEST"},
		{"limit missing period", http.MethodPost, "/v1/admin/rg/users/u1/limits", `{"tenant_id":"t1","kind":1,"value":1}`, http.StatusBadRequest, "RG_INVALID_REQUEST"},
		{"limit malformed body", http.MethodPost, "/v1/admin/rg/users/u1/limits", `{"tenant_id":`, http.StatusBadRequest, "INVALID_REQUEST"},
		{"limit unknown field", http.MethodPost, "/v1/admin/rg/users/u1/limits", `{"tenant_id":"t1","kind":1,"period":1,"value":1,"typo":true}`, http.StatusBadRequest, "INVALID_REQUEST"},
		{"cooling missing tenant", http.MethodPost, "/v1/admin/rg/users/u1/cooling-off", `{"duration":"24h","reason":"risk"}`, http.StatusBadRequest, "INVALID_REQUEST"},
		{"cooling bad duration", http.MethodPost, "/v1/admin/rg/users/u1/cooling-off", `{"tenant_id":"t1","duration":"12h","reason":"risk"}`, http.StatusUnprocessableEntity, "RG_INVALID_REQUEST"},
		{"cooling missing duration", http.MethodPost, "/v1/admin/rg/users/u1/cooling-off", `{"tenant_id":"t1","reason":"risk"}`, http.StatusUnprocessableEntity, "RG_INVALID_REQUEST"},
		{"cooling missing reason", http.MethodPost, "/v1/admin/rg/users/u1/cooling-off", `{"tenant_id":"t1","duration":"24h"}`, http.StatusUnprocessableEntity, "RG_INVALID_REQUEST"},
		{"cooling blank reason", http.MethodPost, "/v1/admin/rg/users/u1/cooling-off", `{"tenant_id":"t1","duration":"24h","reason":"   "}`, http.StatusUnprocessableEntity, "RG_INVALID_REQUEST"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveAuthorizeRequest(t, handler, tc.method, tc.target, tc.body, token)
			assertAdminError(t, rec, tc.wantStatus, tc.wantCode)
		})
	}
	if fake.limitCalls != 0 || fake.coolingCalls != 0 {
		t.Fatalf("invalid requests reached service: limit=%d cooling=%d", fake.limitCalls, fake.coolingCalls)
	}
}

func TestAdminResponsibleServiceErrorMapping(t *testing.T) {
	env := setupAdmin(t)
	token := "Bearer " + adminTestToken
	cases := []struct {
		name       string
		err        error
		target     string
		body       string
		wantStatus int
		wantCode   string
	}{
		{
			name: "invalid limit", err: fmt.Errorf("%w: unknown kind", responsible.ErrInvalidLimit),
			target: "/v1/admin/rg/users/u1/limits", body: `{"tenant_id":"t1","kind":9,"period":1,"value":1}`,
			wantStatus: http.StatusBadRequest, wantCode: "RG_INVALID_REQUEST",
		},
		{
			name: "invalid restriction", err: fmt.Errorf("%w: bad duration", responsible.ErrInvalidRestriction),
			target: "/v1/admin/rg/users/u1/cooling-off", body: `{"tenant_id":"t1","duration":"24h","reason":"risk"}`,
			wantStatus: http.StatusUnprocessableEntity, wantCode: "RG_INVALID_REQUEST",
		},
		{
			name: "unexpected failure", err: errors.New("database exploded"),
			target: "/v1/admin/rg/users/u1/limits", body: `{"tenant_id":"t1","kind":1,"period":1,"value":1}`,
			wantStatus: http.StatusInternalServerError, wantCode: "INTERNAL_ERROR",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeResponsible{err: tc.err}
			handler := env.store.WithResponsible(fake).NewHandler(adminTestToken, adminTestActor)
			rec := serveAuthorizeRequest(t, handler, http.MethodPost, tc.target, tc.body, token)
			assertAdminError(t, rec, tc.wantStatus, tc.wantCode)
			if strings.Contains(rec.Body.String(), "database exploded") {
				t.Fatalf("internal error detail leaked: %s", rec.Body.String())
			}
		})
	}
}
