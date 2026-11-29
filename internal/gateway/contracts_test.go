package gateway

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"bcgame/internal/api"
)

func TestContractRoutesRegisteredAndVisibility(t *testing.T) {
	env := newTestEnv(t, testConfig())
	mux := http.NewServeMux()
	env.server.routes(mux, env.opts)
	cases := []struct {
		method string
		path   string
		public bool
	}{
		{http.MethodGet, "/v1/banners", true},
		{http.MethodGet, "/v1/categories", true},
		{http.MethodGet, "/v1/games?limit=2", true},
		{http.MethodGet, "/v1/games/recent", true},
		{http.MethodGet, "/v1/games/speed-baccarat", true},
		{http.MethodGet, "/v1/tables/table-1", false},
		{http.MethodGet, "/v1/wallets/1/transactions", false},
		{http.MethodGet, "/v1/deposits?limit=2", false},
		{http.MethodGet, "/v1/deposits/d1", false},
		{http.MethodGet, "/v1/withdrawals?limit=2", false},
		{http.MethodGet, "/v1/payment/channels", false},
		{http.MethodGet, "/v1/payment/withdraw-methods", false},
		{http.MethodGet, "/v1/payees", false},
		{http.MethodPost, "/v1/payees", false},
		{http.MethodDelete, "/v1/payees/p1", false},
		{http.MethodGet, "/v1/promotions", false},
		{http.MethodPost, "/v1/promotions/p1/claim", false},
		{http.MethodGet, "/v1/agent/summary", false},
		{http.MethodGet, "/v1/agent/subordinates", false},
		{http.MethodGet, "/v1/agent/commissions?days=30", false},
		{http.MethodGet, "/v1/kyc", false},
		{http.MethodPost, "/v1/kyc", false},
		{http.MethodPost, "/v1/kyc/files", false},
		{http.MethodGet, "/v1/auth/2fa", false},
		{http.MethodPost, "/v1/auth/2fa/enroll", false},
		{http.MethodPost, "/v1/auth/2fa/activate", false},
		{http.MethodPost, "/v1/auth/2fa/disable", false},
		{http.MethodPost, "/v1/auth/login", true},
		{http.MethodPost, "/v1/auth/refresh", true},
		{http.MethodPost, "/v1/auth/logout", true},
		{http.MethodPost, "/v1/admin/auth/revoke", false},
		{http.MethodGet, "/v1/me", false},
		{http.MethodPost, "/v1/withdrawals", false},
		{http.MethodGet, "/v1/bets?limit=2", false},
		{http.MethodGet, "/v1/bets/b1", false},
		{http.MethodGet, "/v1/bets/b1/settlement", false},
		{http.MethodGet, "/v1/tables/table-1/rounds?limit=2", false},
		{http.MethodGet, "/v1/tables/table-1/rounds/current", false},
		{http.MethodPost, "/v1/bets", false},
	}
	public := make(map[string]bool, len(PublicRoutes))
	for _, pattern := range PublicRoutes {
		public[pattern] = true
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		_, pattern := mux.Handler(req)
		if pattern == "" || pattern == "/" {
			t.Fatalf("%s %s is not registered", tc.method, tc.path)
		}
		if got := public[pattern]; got != tc.public {
			t.Fatalf("%s %s resolved to %q, public=%v, want %v", tc.method, tc.path, pattern, got, tc.public)
		}
	}
}

func TestWave2PublicLobbyRoutes(t *testing.T) {
	env := newTestEnv(t, testConfig())
	for _, path := range []string{"/v1/banners", "/v1/categories", "/v1/games?limit=2", "/v1/games/recent", "/v1/games/speed-baccarat"} {
		rec := env.request(t, http.MethodGet, path, nil, "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200; body=%s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestWave2PrivateRoutesRequireAuthentication(t *testing.T) {
	env := newTestEnv(t, testConfig())
	cases := []struct{ method, path string }{
		{http.MethodGet, "/v1/tables/table-1"},
		{http.MethodGet, "/v1/wallets/1/transactions"},
		{http.MethodGet, "/v1/deposits"},
		{http.MethodGet, "/v1/deposits/d1"},
		{http.MethodGet, "/v1/withdrawals"},
		{http.MethodGet, "/v1/payment/channels"},
		{http.MethodGet, "/v1/payment/withdraw-methods"},
		{http.MethodGet, "/v1/payees"},
		{http.MethodPost, "/v1/payees"},
		{http.MethodDelete, "/v1/payees/p1"},
		{http.MethodGet, "/v1/promotions"},
		{http.MethodPost, "/v1/promotions/p1/claim"},
		{http.MethodGet, "/v1/agent/summary"},
		{http.MethodGet, "/v1/agent/subordinates"},
		{http.MethodGet, "/v1/agent/commissions"},
		{http.MethodGet, "/v1/kyc"},
		{http.MethodPost, "/v1/kyc"},
		{http.MethodPost, "/v1/kyc/files"},
		{http.MethodGet, "/v1/auth/2fa"},
		{http.MethodPost, "/v1/auth/2fa/enroll"},
		{http.MethodPost, "/v1/auth/2fa/activate"},
		{http.MethodPost, "/v1/auth/2fa/disable"},
		{http.MethodGet, "/v1/bets"},
	}
	for _, tc := range cases {
		rec := env.request(t, tc.method, tc.path, nil, "", nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s status = %d, want 401; body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestGatewayRejectsOversizedJSONWith413(t *testing.T) {
	env := newTestEnv(t, testConfig())
	rec := env.requestRaw(t, http.MethodPost, "/v1/auth/register", `{"username":"`+strings.Repeat("a", maxRequestBody)+`"}`, "", nil)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized JSON status = %d, want 413; body=%s", rec.Code, rec.Body.String())
	}
}

func TestGatewayRecoversPanic(t *testing.T) {
	env := newTestEnv(t, testConfig())
	mux := http.NewServeMux()
	mux.HandleFunc("GET /__panic", func(http.ResponseWriter, *http.Request) { panic("private panic detail") })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := api.RequestID(env.server.security(api.Logging(logger, api.Recover(logger, mux))))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/__panic", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("panic status = %d", rec.Code)
	}
	if code, _, requestID := decodeError(t, rec); code != "INTERNAL" || requestID == "" {
		t.Fatalf("panic envelope = %q/%q", code, requestID)
	}
	if strings.Contains(rec.Body.String(), "private panic detail") {
		t.Fatal("panic detail leaked to client")
	}
}

func TestGatewaySecurityHeaders(t *testing.T) {
	env := newTestEnv(t, testConfig())
	for _, path := range []string{"/healthz", "/v1/auth/login", "/v1/me"} {
		rec := env.request(t, http.MethodGet, path, nil, "", nil)
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("%s X-Content-Type-Options = %q", path, got)
		}
		if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
			t.Fatalf("%s Referrer-Policy = %q", path, got)
		}
		if strings.HasPrefix(path, "/v1/") && rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s Cache-Control = %q", path, rec.Header().Get("Cache-Control"))
		}
	}
}
