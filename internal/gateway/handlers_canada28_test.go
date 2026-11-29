package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"bcgame/internal/api"
	"bcgame/internal/canada28"
	"bcgame/internal/draw"
)

const canada28VaultPassword = "canada28-vault-secret"

type canada28VaultEnv struct {
	*testEnv
	draws *draw.Store
	vault *draw.Vault
}

// newCanada28VaultEnv assembles the production-shaped gateway with the shared
// draw vault attached, which is what makes the early-result preview exist.
func newCanada28VaultEnv(t *testing.T, withVault bool) canada28VaultEnv {
	t.Helper()
	cfg := testConfig()
	cfg.AdminToken = "canada28-admin-token"
	cfg.AdminActor = "canada28-admin"
	env := newTestEnv(t, cfg)
	applyMigrations(t, env.ctx, env.gamePool, "../../db/game/migrations/013_canada28.sql")
	if _, err := env.gamePool.Exec(env.ctx, `
		INSERT INTO game_tables (id, tenant_id, game_id, currency, min_bet_minor, max_bet_minor, status)
		VALUES ('ca-table', 't1', 'canada28', 'CNY', 1, 1000000, 1);
		INSERT INTO rounds (id, tenant_id, table_id, round_no, status, opened_at, lock_at, draw_at)
		VALUES ('ca-round', 't1', 'ca-table', 1, 1, now() - interval '1 hour', now() + interval '1 hour', now() + interval '2 hours')`); err != nil {
		t.Fatalf("seed canada28 table/round: %v", err)
	}
	service := canada28.NewService(env.gamePool, env.game, env.ledger)
	t.Cleanup(service.Close)
	env.opts.Canada28 = service
	out := canada28VaultEnv{testEnv: env}
	if withVault {
		draws, err := draw.NewStore(env.gamePool)
		if err != nil {
			t.Fatalf("draw store: %v", err)
		}
		vault, err := draw.NewVault(draws, draw.VaultConfig{PasswordHash: canada28VaultPassword})
		if err != nil {
			t.Fatalf("draw vault: %v", err)
		}
		env.opts.TableGameDraws = draws
		env.opts.TableGameVault = vault
		out.draws, out.vault = draws, vault
	}
	mux := http.NewServeMux()
	env.server.routes(mux, env.opts)
	env.server.handler = mux
	return out
}

// createSealedPeriod drives the admin lifecycle route so the sealed digits come
// from production code paths rather than hand-written SQL.
func (e canada28VaultEnv) createSealedPeriod(t *testing.T, periodID string, periodNo int64) map[string]any {
	t.Helper()
	now := time.Now().UTC()
	rec := e.request(t, http.MethodPost, "/v1/admin/canada28/periods?tenant_id=t1", map[string]any{
		"round_id": periodID, "table_id": "ca-table", "period_no": periodNo,
		"betting_opens_at": now.Add(-time.Hour), "betting_closes_at": now.Add(time.Hour),
		"draw_at": now.Add(2 * time.Hour),
	}, e.server.cfg.AdminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("create period = %d body=%s", rec.Code, rec.Body.String())
	}
	return decodeData(t, rec)
}

func (e canada28VaultEnv) vaultAudits(t *testing.T, periodID string) int {
	t.Helper()
	var audits int
	if err := e.gamePool.QueryRow(e.ctx, `
		SELECT count(*) FROM draw_vault_audits WHERE tenant_id = 't1' AND draw_id = $1`, periodID).Scan(&audits); err != nil {
		t.Fatalf("count vault audits: %v", err)
	}
	return audits
}

func TestCanada28VaultPreviewRevealsSealedResultDuringBetting(t *testing.T) {
	env := newCanada28VaultEnv(t, true)
	token, _ := env.registerAndLogin(t, "canada28_vault", "Str0ng!Passw0rd")
	period := env.createSealedPeriod(t, "ca-round", 20261130001)
	periodID, _ := period["id"].(string)
	if periodID == "" || period["status"] != "betting_open" || period["commitment"] == "" {
		t.Fatalf("unexpected sealed period: %v", period)
	}
	if _, ok := period["digits"]; ok {
		t.Fatalf("admin create response leaked digits: %v", period)
	}

	// A player must not reach a preview at all, and the miss must not even audit.
	rec := env.request(t, http.MethodPost, "/v1/games/canada28/periods/"+periodID+"/vault-preview",
		map[string]any{"password": canada28VaultPassword, "reason": "player probe"}, token, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("player vault-preview must not be mounted, status = %d body=%s", rec.Code, rec.Body.String())
	}
	if audits := env.vaultAudits(t, periodID); audits != 0 {
		t.Fatalf("player probe audits = %d, want 0", audits)
	}

	adminPath := "/v1/admin/canada28/periods/" + periodID + "/vault-preview?tenant_id=t1"
	rec = env.request(t, http.MethodPost, adminPath, map[string]any{
		"password": canada28VaultPassword, "reason": "audit verification",
	}, "wrong-admin-token", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong admin token = %d body=%s", rec.Code, rec.Body.String())
	}

	// Reason is mandatory: an unexplained peek must fail closed and stay logged.
	rec = env.request(t, http.MethodPost, adminPath, map[string]any{
		"password": canada28VaultPassword, "reason": "  ",
	}, env.server.cfg.AdminToken, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing reason = %d body=%s", rec.Code, rec.Body.String())
	}

	rec = env.request(t, http.MethodPost, adminPath, map[string]any{
		"password": "wrong", "reason": "audit verification",
	}, env.server.cfg.AdminToken, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong vault password = %d body=%s", rec.Code, rec.Body.String())
	}
	if code, _, _ := decodeError(t, rec); code != "VAULT_AUTH_FAILED" {
		t.Fatalf("wrong vault password code = %q", code)
	}

	rec = env.request(t, http.MethodPost, adminPath, map[string]any{
		"password": canada28VaultPassword, "reason": "audit verification", "actor": "forged-actor",
	}, env.server.cfg.AdminToken, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("forged actor must be rejected, status = %d body=%s", rec.Code, rec.Body.String())
	}

	rec = env.request(t, http.MethodPost, adminPath, map[string]any{
		"password": canada28VaultPassword, "reason": "audit verification",
	}, env.server.cfg.AdminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("vault preview = %d body=%s", rec.Code, rec.Body.String())
	}
	preview := decodeData(t, rec)
	resultText, _ := preview["result"].(string)
	if !regexp.MustCompile(`^\d,\d,\d$`).MatchString(resultText) {
		t.Fatalf("preview result = %q, want three comma-separated digits", resultText)
	}
	if preview["server_seed"] == "" || preview["nonce"] == "" || preview["commitment"] != period["commitment"] {
		t.Fatalf("preview did not reveal the committed seed material: %v", preview)
	}
	watermark, _ := preview["watermark"].(map[string]any)
	if watermark["ttl_seconds"] != float64(60) || watermark["text"] == "" {
		t.Fatalf("unexpected watermark: %v", watermark)
	}
	if preview["status"] != "betting_open" {
		t.Fatalf("preview mutated period status to %v", preview["status"])
	}

	var actor, outcome string
	if err := env.gamePool.QueryRow(env.ctx, `
		SELECT actor, outcome FROM draw_vault_audits
		WHERE tenant_id = 't1' AND draw_id = $1 ORDER BY id DESC LIMIT 1`, periodID).Scan(&actor, &outcome); err != nil {
		t.Fatalf("read vault audit: %v", err)
	}
	if actor != env.server.cfg.AdminActor || outcome != "success" {
		t.Fatalf("vault audit actor/outcome = %q/%q, want %q/success", actor, outcome, env.server.cfg.AdminActor)
	}

	// The peek is read-only: players still see the safe projection.
	rec = env.request(t, http.MethodGet, "/v1/games/canada28/periods/"+periodID, nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("player period = %d body=%s", rec.Code, rec.Body.String())
	}
	if body := rec.Body.String(); strings.Contains(body, "digits") || strings.Contains(body, "server_seed") ||
		strings.Contains(body, resultText) {
		t.Fatalf("player period leaked the sealed result: %s", body)
	}
}

func TestCanada28VaultPreviewIsUnmountedWithoutVaultAndRejectsForeignDraws(t *testing.T) {
	env := newCanada28VaultEnv(t, false)
	period := env.createSealedPeriod(t, "ca-round", 20261130002)
	periodID, _ := period["id"].(string)
	rec := env.request(t, http.MethodPost, "/v1/admin/canada28/periods/"+periodID+"/vault-preview?tenant_id=t1",
		map[string]any{"password": canada28VaultPassword, "reason": "no vault"}, env.server.cfg.AdminToken, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("vault preview without a configured vault = %d body=%s, want 404", rec.Code, rec.Body.String())
	}

	draws, err := draw.NewStore(env.gamePool)
	if err != nil {
		t.Fatalf("draw store: %v", err)
	}
	vault, err := draw.NewVault(draws, draw.VaultConfig{PasswordHash: canada28VaultPassword})
	if err != nil {
		t.Fatalf("draw vault: %v", err)
	}
	// A foreign draw that is genuinely sealable: without the game check the
	// Canada28 route would hand out another game's sealed result.
	now := time.Now().UTC()
	if _, err := draws.CreateDraw(env.ctx, draw.CreateDrawInput{
		ID: "sicbo-lookalike", TenantID: "t1", GameID: "sicbo", TableID: "ca-table",
		PeriodNo: 1, RoundNo: 1, Result: "4,5,6",
		BettingOpensAt: now.Add(-time.Hour), BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour),
	}); err != nil {
		t.Fatalf("seed foreign draw: %v", err)
	}
	guarded := http.NewServeMux()
	if err := RegisterCanada28VaultPreview(guarded, draws, vault); err != nil {
		t.Fatalf("register vault preview: %v", err)
	}
	r := httptest.NewRequest(http.MethodPost, "/v1/admin/canada28/periods/sicbo-lookalike/vault-preview",
		strings.NewReader(`{"password":"`+canada28VaultPassword+`","reason":"cross-game probe"}`))
	w := httptest.NewRecorder()
	guarded.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated preview = %d body=%s, want fail-closed 401", w.Code, w.Body.String())
	}
	r = httptest.NewRequest(http.MethodPost, "/v1/admin/canada28/periods/sicbo-lookalike/vault-preview",
		strings.NewReader(`{"password":"`+canada28VaultPassword+`","reason":"cross-game probe"}`))
	r = r.WithContext(api.WithIdentity(context.Background(), api.Identity{TenantID: "t1", UserID: "canada28-admin"}))
	w = httptest.NewRecorder()
	guarded.ServeHTTP(w, r)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("foreign game preview = %d body=%s, want 422", w.Code, w.Body.String())
	}
	if audits := env.vaultAudits(t, "sicbo-lookalike"); audits != 0 {
		t.Fatalf("foreign draw audits = %d, want 0", audits)
	}
	if err := RegisterCanada28VaultPreview(http.NewServeMux(), nil, vault); err == nil {
		t.Fatal("vault preview must require the draw store")
	}
	if err := RegisterCanada28VaultPreview(http.NewServeMux(), draws, nil); err == nil {
		t.Fatal("vault preview must require the vault")
	}
}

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
