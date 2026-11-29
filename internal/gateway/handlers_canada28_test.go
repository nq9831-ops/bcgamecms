package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"bcgame/internal/api"
	"bcgame/internal/canada28"
)

func TestRegisterCanada28RoutesRequiresIdentityAndRejectsUnknownFields(t *testing.T) {
	mux := http.NewServeMux()
	RegisterCanada28Routes(mux, nil, func(*http.Request) bool { return false })
	tests := []struct {
		method, path, body string
		identity           bool
		status             int
	}{
		{http.MethodPost, "/v1/games/canada28/bets", `{}`, false, http.StatusUnauthorized},
		{http.MethodPost, "/v1/games/canada28/bets", `{"period_id":"p","selection":"big","stake_minor":100,"currency":"CNY","idempotency_key":"k","odds":999}`, true, http.StatusBadRequest},
		{http.MethodGet, "/v1/admin/canada28/odds", "", true, http.StatusForbidden},
		{http.MethodGet, "/v1/games/canada28/periods/p", "", false, http.StatusUnauthorized},
		{http.MethodPost, "/v1/admin/canada28/periods/p/reveal", "", true, http.StatusForbidden},
	}
	for _, tc := range tests {
		r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.identity {
			r = r.WithContext(api.WithIdentity(context.Background(), api.Identity{TenantID: "t1", UserID: "u1"}))
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Errorf("%s %s status = %d, want %d: %s", tc.method, tc.path, w.Code, tc.status, w.Body.String())
		}
		var envelope map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCanada28ProductionRoutesRequirePlayerAndAdminAuthentication(t *testing.T) {
	cfg := DefaultConfig()
	cfg.AdminToken = "canada28-admin-token"
	env := newTestEnv(t, cfg)
	applyMigrations(t, env.ctx, env.gamePool, "../../db/game/migrations/013_canada28.sql")
	service := canada28.NewService(env.gamePool, env.game, env.ledger)
	t.Cleanup(service.Close)
	opts := env.opts
	opts.Canada28 = service
	mux := http.NewServeMux()
	env.server.routes(mux, opts)
	env.server.handler = mux

	rec := env.request(t, http.MethodGet, "/v1/games/canada28/periods/current", nil, "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated current period = %d body=%s", rec.Code, rec.Body.String())
	}
	token, _ := env.registerAndLogin(t, "canada28_wiring", "Str0ng!Passw0rd")
	rec = env.request(t, http.MethodGet, "/v1/games/canada28/periods/current", nil, token, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("authenticated current period = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodGet, "/v1/admin/canada28/odds", nil, "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated admin odds = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodPut, "/v1/admin/canada28/odds", canada28.DefaultOdds(), cfg.AdminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("authenticated admin odds update = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodGet, "/v1/admin/canada28/odds", nil, cfg.AdminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("authenticated admin odds = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestCanada28AdminAuditActorComesFromIdentityNotClient(t *testing.T) {
	env := newTestEnv(t, DefaultConfig())
	applyMigrations(t, env.ctx, env.gamePool,
		"../../db/game/migrations/013_canada28.sql")
	service := canada28.NewService(env.gamePool, env.game, env.ledger)
	t.Cleanup(service.Close)
	mux := http.NewServeMux()
	RegisterCanada28Routes(mux, service, func(*http.Request) bool { return true })
	validOdds, err := json.Marshal(canada28.DefaultOdds())
	if err != nil {
		t.Fatal(err)
	}
	forged := strings.TrimSuffix(string(validOdds), "}") + `,"actor":"forged-admin"}`
	r := httptest.NewRequest(http.MethodPut, "/v1/admin/canada28/odds", strings.NewReader(forged))
	r = r.WithContext(api.WithIdentity(context.Background(), api.Identity{TenantID: "t1", UserID: "real-admin"}))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("forged actor status = %d: %s", w.Code, w.Body.String())
	}
	r = httptest.NewRequest(http.MethodPut, "/v1/admin/canada28/odds", strings.NewReader(string(validOdds)))
	r = r.WithContext(api.WithIdentity(context.Background(), api.Identity{TenantID: "t1", UserID: "real-admin"}))
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("valid odds status = %d: %s", w.Code, w.Body.String())
	}
	var actor string
	if err := env.gamePool.QueryRow(env.ctx, `SELECT actor FROM canada28_admin_audits WHERE action='odds.update'`).Scan(&actor); err != nil {
		t.Fatal(err)
	}
	if actor != "real-admin" {
		t.Fatalf("audit actor = %q, want authenticated identity", actor)
	}
}

func TestCanada28BetRequestDoesNotTrustClientSelectionAliases(t *testing.T) {
	mux := http.NewServeMux()
	RegisterCanada28Routes(mux, nil, func(*http.Request) bool { return false })
	r := httptest.NewRequest(http.MethodPost, "/v1/games/canada28/bets", strings.NewReader(`{"period_id":"p","selection":"number:01","stake_minor":100,"currency":"CNY","idempotency_key":"k"}`))
	r = r.WithContext(api.WithIdentity(context.Background(), api.Identity{TenantID: "t1", UserID: "u1"}))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "digits") || strings.Contains(w.Body.String(), "server_seed") {
		t.Fatalf("error leaked vault fields: %s", w.Body.String())
	}
	_ = canada28.GameID
}
