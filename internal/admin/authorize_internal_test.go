package admin

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestAuthorizeRoutePermissionMatrix(t *testing.T) {
	tests := []struct {
		method string
		path   string
		want   string
	}{
		{http.MethodGet, "/v1/admin/deposits", "reports.view"},
		{http.MethodGet, "/v1/admin/withdrawals", "withdrawals.view"},
		{http.MethodGet, "/v1/admin/bets", "reports.view"},
		{http.MethodGet, "/v1/admin/draws", "reports.view"},
		{http.MethodGet, "/v1/admin/draws/draw-1", "reports.view"},
		{http.MethodPost, "/v1/admin/draws/draw-1/vault-preview", "reports.view"},
		{http.MethodGet, "/v1/admin/diffs", "diffs.view"},
		{http.MethodGet, "/v1/admin/users", "reports.view"},
		{http.MethodGet, "/v1/admin/games", "games.view"},
		{http.MethodPatch, "/v1/admin/games/speed-baccarat/display", "games.manage"},
		{http.MethodPatch, "/v1/admin/games/speed-baccarat/accepting", "games.manage"},
		{http.MethodGet, "/v1/admin/reports/daily", "reports.view"},
		{http.MethodGet, "/v1/admin/metrics", "reports.view"},
		{http.MethodPost, "/v1/admin/diffs/1/request-credit", "diffs.request_credit"},
		{http.MethodPost, "/v1/admin/diffs/1/approve-credit", "diffs.approve_credit"},
		{http.MethodPost, "/v1/admin/diffs/1/reject", "diffs.reject"},
		{http.MethodPost, "/v1/admin/diffs/1/close", "diffs.close"},
		{http.MethodPost, "/v1/admin/withdrawals/1/approve", "withdrawals.approve"},
		{http.MethodPost, "/v1/admin/withdrawals/1/reject", "withdrawals.reject"},
		{http.MethodPost, "/v1/admin/withdrawals/1/payout", "withdrawals.payout"},
		{http.MethodGet, "/v1/admin/withdrawals/1/payout", "withdrawals.view"},
		{http.MethodGet, "/v1/admin/kyc", "kyc.view"},
		{http.MethodPost, "/v1/admin/kyc/kyc-1/approve", "kyc.review"},
		{http.MethodPost, "/v1/admin/kyc/kyc-1/reject", "kyc.review"},
		{http.MethodGet, "/v1/admin/kyc/kyc-1/files/front", "kyc.files"},
		{http.MethodGet, "/v1/admin/risk/rules", "risk.rules.view"},
		{http.MethodPost, "/v1/admin/risk/rules", "risk.rules.manage"},
		{http.MethodPatch, "/v1/admin/risk/rules/1", "risk.rules.manage"},
		{http.MethodDelete, "/v1/admin/risk/rules/1", "risk.rules.manage"},
		{http.MethodGet, "/v1/admin/rbac/users", "rbac.view"},
		{http.MethodGet, "/v1/admin/rbac/roles", "rbac.view"},
		{http.MethodGet, "/v1/admin/rbac/permissions", "rbac.view"},
		{http.MethodPost, "/v1/admin/rbac/users/1/roles", "rbac.manage"},
		{http.MethodDelete, "/v1/admin/rbac/users/1/roles/1", "rbac.manage"},
		{http.MethodPost, "/v1/admin/recon/batches/import", "reports.manage"},
		{http.MethodGet, "/v1/admin/recon/entries", "reports.view"},
		{http.MethodPost, "/v1/admin/recon/entries/1/close", "reports.manage"},
		{http.MethodGet, "/v1/admin/recon/integrity", "reports.view"},
		{http.MethodPost, "/v1/admin/recon/integrity/1/close", "reports.manage"},
		{http.MethodGet, "/v1/admin/tickets", "tickets.view"},
		{http.MethodGet, "/v1/admin/tickets/1", "tickets.view"},
		{http.MethodPost, "/v1/admin/tickets", "tickets.manage"},
		{http.MethodPatch, "/v1/admin/tickets/1", "tickets.manage"},
		{http.MethodPost, "/v1/admin/tickets/1/messages", "tickets.manage"},
		{http.MethodGet, "/v1/admin/unknown", ""},
		{http.MethodPost, "/v1/admin/diffs", ""},
		{http.MethodGet, "/v1/admin/diffs/1/close", ""},
		{http.MethodGet, "/v1/admin/diffs/", ""},
		{http.MethodPost, "/v1/admin/diffs%2F1/request-credit", ""},
	}
	for _, tc := range tests {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := routePermission(req); got != tc.want {
				t.Fatalf("routePermission = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAuthorizeAuditEventMerge(t *testing.T) {
	params := mergeAuditEvent(`{"tenant_id":["t1"]}`, auditEvent{
		Action: "kyc.file.download", ResourceID: "file-1", Kind: "front", Bytes: 42,
	})
	var got map[string]json.RawMessage
	if err := json.Unmarshal([]byte(params), &got); err != nil {
		t.Fatalf("decode merged params: %v", err)
	}
	for key, want := range map[string]string{
		"event": `"kyc.file.download"`, "resource_id": `"file-1"`, "kind": `"front"`, "bytes": `42`,
	} {
		if string(got[key]) != want {
			t.Errorf("%s = %s, want %s", key, got[key], want)
		}
	}
	if !strings.Contains(params, `"tenant_id":["t1"]`) {
		t.Fatalf("event merge lost request params: %s", params)
	}
}
