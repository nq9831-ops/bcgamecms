package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"bcgame/internal/api"
	"bcgame/internal/draw"
	"bcgame/internal/racing"
)

// TestRacingAdminRoutesRequireOperatorIdentity mirrors the aviator guard: the
// racing lifecycle is an operator surface, so an unauthenticated or
// non-operator caller never reaches the kernel.
func TestRacingAdminRoutesRequireOperatorIdentity(t *testing.T) {
	lifecyclePaths := []string{
		"/v1/admin/racing/rounds",
		"/v1/admin/racing/rounds/round-1/close",
		"/v1/admin/racing/rounds/round-1/reveal",
		"/v1/admin/racing/rounds/round-1/settle",
		"/v1/admin/racing/rounds/round-1/void",
	}
	anonymous := func(next http.Handler) http.Handler { return next }
	withIdentity := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := api.WithIdentity(r.Context(), api.Identity{TenantID: "t1", UserID: "ops-1"})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
	for _, probe := range []struct {
		name         string
		authenticate func(http.Handler) http.Handler
		authorize    func(*http.Request) bool
		status       int
	}{
		{"no identity", anonymous, nil, http.StatusUnauthorized},
		{"identity without operator permission", withIdentity, func(*http.Request) bool { return false }, http.StatusForbidden},
	} {
		mux := http.NewServeMux()
		if err := RegisterRacingAdmin(mux, nil, RacingAdminDeps{
			Authenticate: probe.authenticate, Authorize: probe.authorize,
			Draws: &draw.Store{}, Vault: &draw.Vault{},
		}); err != nil {
			t.Fatalf("%s: register: %v", probe.name, err)
		}
		for _, path := range append(append([]string{}, lifecyclePaths...), "/v1/admin/racing/rounds/round-1/vault-preview") {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"reason":"ops","password":"x"}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != probe.status {
				t.Errorf("%s %s status = %d, want %d: %s", probe.name, path, rec.Code, probe.status, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "server_seed") {
				t.Errorf("%s %s leaked reveal material: %s", probe.name, path, rec.Body.String())
			}
		}
	}
	if err := RegisterRacingAdmin(nil, &racing.Service{}, RacingAdminDeps{}); err == nil {
		t.Fatal("nil mux must be rejected")
	}
	if err := RegisterRacingAdmin(http.NewServeMux(), &racing.Service{}, RacingAdminDeps{}); err == nil {
		t.Fatal("racing admin routes must require the admin authenticator")
	}
	if err := RegisterRacingAdmin(http.NewServeMux(), &racing.Service{}, RacingAdminDeps{
		Authenticate: func(next http.Handler) http.Handler { return next }, Draws: &draw.Store{},
	}); err == nil {
		t.Fatal("a preview route without a vault must be refused")
	}
}

// TestRacingAdminRoundLifecycleDrivesSealedRound walks the operator lifecycle on
// the real kernel and proves the operator routes stay open when the backoffice
// switch closes the game for new stakes.
func TestRacingAdminRoundLifecycleDrivesSealedRound(t *testing.T) {
	env := newGameAdminEnv(t, gameAdminSetup{vaultPassword: gameVaultPassword})
	// The player is created before the round: the round below has a real deadline,
	// and registering a wallet costs seconds it should not have to absorb.
	token, userID := env.registerAndLogin(t, "racing_ops_player", "Str0ng!Passw0rd")
	env.fundWallet(t, "t1", userID, "CNY", 100_000)
	round := env.createAdminRound(t, "racing", "racing-ops", shortGameRound())
	if round["status"] != "betting_open" || round["game_id"] != racing.GameID {
		t.Fatalf("unexpected created racing round: %v", round)
	}
	if body, _ := json.Marshal(round); bytes.Contains(body, []byte(`"result"`)) ||
		bytes.Contains(body, []byte(`"racers"`)) || bytes.Contains(body, []byte(`"server_seed"`)) {
		t.Fatalf("admin create leaked the sealed finishing order: %s", body)
	}
	rec := env.admin(t, http.MethodPost, "/v1/admin/racing/rounds?tenant_id=t1", map[string]any{
		"id": "racing-forged", "table_id": "ops-table", "period_no": 1, "round_no": 1, "racer_count": 8,
		"actor": "forged-actor", "betting_opens_at": liveGameRound().opens,
		"betting_closes_at": liveGameRound().closes, "draw_at": liveGameRound().drawsAt,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("forged actor on create = %d body=%s, want 400", rec.Code, rec.Body.String())
	}

	rec = env.request(t, http.MethodPost, "/v1/racing/rounds/racing-ops/bets", map[string]any{
		"amount_minor": 5_000, "currency": "CNY", "market": "win", "selection": "racer-1",
	}, token, map[string]string{"Idempotency-Key": "racing-ops-bet"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("player racing bet = %d body=%s", rec.Code, rec.Body.String())
	}
	// Players keep no operator surface, on either path shape.
	for _, path := range []string{
		"/v1/racing/rounds", "/v1/racing/rounds/racing-ops/close", "/v1/racing/rounds/racing-ops/reveal",
		"/v1/racing/rounds/racing-ops/settle", "/v1/racing/rounds/racing-ops/void",
		"/v1/racing/rounds/racing-ops/vault-preview",
	} {
		rec = env.request(t, http.MethodPost, path, map[string]any{"reason": "player probe"}, token, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("player route %s must not exist, status = %d body=%s", path, rec.Code, rec.Body.String())
		}
	}
	for _, path := range []string{
		"/v1/admin/racing/rounds/racing-ops/settle", gameVaultPath("racing", "racing-ops"),
	} {
		rec = env.request(t, http.MethodPost, path, map[string]any{"reason": "player probe"}, token, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("player on %s status = %d, want 401: %s", path, rec.Code, rec.Body.String())
		}
	}

	// Close the game for new stakes: settlement must still be possible, otherwise
	// a switched-off game would strand frozen stakes forever.
	if _, err := env.catalog.SetAccepting(env.ctx, "t1", racing.GameID, false, gameAdminActor); err != nil {
		t.Fatalf("switch racing off: %v", err)
	}
	env.awaitGameDeadline(t, "racing-ops")
	if rec = env.admin(t, http.MethodPost, "/v1/admin/racing/rounds/racing-ops/close?tenant_id=t1", nil); rec.Code != http.StatusOK {
		t.Fatalf("admin close = %d body=%s", rec.Code, rec.Body.String())
	}
	if decodeData(t, rec)["status"] != "betting_closed" {
		t.Fatalf("unexpected closed round: %v", decodeData(t, rec))
	}
	rec = env.admin(t, http.MethodPost, "/v1/admin/racing/rounds/racing-ops/reveal?tenant_id=t1", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin reveal = %d body=%s", rec.Code, rec.Body.String())
	}
	revealed := decodeData(t, rec)
	if revealed["status"] != "result_published" {
		t.Fatalf("revealed status = %v", revealed["status"])
	}
	racers, _ := revealed["result"].(map[string]any)
	if racers == nil {
		t.Fatalf("revealed round carries no published result: %v", revealed)
	}
	rec = env.admin(t, http.MethodPost, "/v1/admin/racing/rounds/racing-ops/settle?tenant_id=t1", nil)
	if rec.Code != http.StatusOK || decodeData(t, rec)["settled"] != float64(1) {
		t.Fatalf("admin settle = %d body=%s", rec.Code, rec.Body.String())
	}
	if status, _ := env.roundStatus(t, "racing-ops"); status != "settled" {
		t.Fatalf("racing round status = %s, want settled", status)
	}

	env.createAdminRound(t, "racing", "racing-void", closedGameRound())
	if rec = env.admin(t, http.MethodPost, "/v1/admin/racing/rounds/racing-void/close?tenant_id=t1", nil); rec.Code != http.StatusOK {
		t.Fatalf("void round close = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = env.admin(t, http.MethodPost, "/v1/admin/racing/rounds/racing-void/void?tenant_id=t1",
		map[string]any{"reason": "race abandoned"})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin void = %d body=%s", rec.Code, rec.Body.String())
	}
	if voided := decodeData(t, rec); voided["status"] != "voided" || voided["void_reason"] != "race abandoned" {
		t.Fatalf("unexpected voided racing round: %v", voided)
	}
}

// TestRacingVaultPreviewUsesLuckyRacingGameID is the game-identity check for
// racing: the catalogue key is "lucky-racing", so an aviator round must be
// rejected on the racing route even though both games share the draws table.
func TestRacingVaultPreviewUsesLuckyRacingGameID(t *testing.T) {
	if racing.GameID != "lucky-racing" {
		t.Fatalf("racing.GameID = %q, the operator route is keyed on this value", racing.GameID)
	}
	env := newGameAdminEnv(t, gameAdminSetup{vaultPassword: gameVaultPassword})
	if round := env.createAdminRound(t, "aviator", "aviator-foreign", liveGameRound()); round["game_id"] != "aviator" {
		t.Fatalf("aviator round game_id = %v", round["game_id"])
	}
	rec := env.admin(t, http.MethodPost, gameVaultPath("racing", "aviator-foreign"),
		previewRequestBody(gameVaultPassword, "cross-game probe"))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("cross-game preview = %d body=%s, want 422", rec.Code, rec.Body.String())
	}
	for _, outcome := range []string{"success", "invalid_password", "locked"} {
		if audits := env.vaultAudits(t, "aviator-foreign", outcome); audits != 0 {
			t.Fatalf("cross-game %s audits = %d, want 0", outcome, audits)
		}
	}
	round := env.createAdminRound(t, "racing", "racing-peek", liveGameRound())
	if round["game_id"] != racing.GameID {
		t.Fatalf("racing round game_id = %v", round["game_id"])
	}
	rec = env.admin(t, http.MethodPost, gameVaultPath("racing", "racing-peek"),
		previewRequestBody(gameVaultPassword, "verify the finishing order"))
	if rec.Code != http.StatusOK {
		t.Fatalf("racing preview = %d body=%s", rec.Code, rec.Body.String())
	}
	preview := decodeData(t, rec)
	sealed, _ := preview["result"].(string)
	var result racing.RaceResult
	if err := json.Unmarshal([]byte(sealed), &result); err != nil || len(result.Racers) != 8 {
		t.Fatalf("preview result = %q (%v), want eight sealed racers", sealed, err)
	}
	if preview["server_seed"] == "" || preview["nonce"] == "" {
		t.Fatalf("preview withheld the reveal material: %v", preview)
	}
	if preview["status"] != "betting_open" {
		t.Fatalf("preview mutated the round: %v", preview["status"])
	}
	watermark, _ := preview["watermark"].(map[string]any)
	if watermark["ttl_seconds"] != float64(60) {
		t.Fatalf("unexpected watermark: %v", watermark)
	}
	if actor, outcome := env.lastVaultAudit(t, "racing-peek"); actor != gameAdminActor || outcome != "success" {
		t.Fatalf("vault audit actor/outcome = %q/%q, want %q/success", actor, outcome, gameAdminActor)
	}
	// The preview changes nothing: the round is still open and unrevealed, and the
	// player projection keeps no trace of the finishing order.
	if status, revealed := env.roundStatus(t, "racing-peek"); status != "betting_open" || revealed {
		t.Fatalf("racing round moved: status=%s revealed=%v", status, revealed)
	}
	playerToken, _ := env.registerAndLogin(t, "racing_peek_player", "Str0ng!Passw0rd")
	rec = env.request(t, http.MethodGet, "/v1/racing/rounds/racing-peek", nil, playerToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("player round = %d body=%s", rec.Code, rec.Body.String())
	}
	if leaked := rec.Body.String(); strings.Contains(leaked, "server_seed") ||
		strings.Contains(leaked, `"result"`) || strings.Contains(leaked, `"position"`) {
		t.Fatalf("player round leaked the sealed result: %s", leaked)
	}
	// Players have no preview surface on the racing side either.
	rec = env.request(t, http.MethodPost, "/v1/racing/rounds/racing-peek/vault-preview",
		previewRequestBody(gameVaultPassword, "player probe"), playerToken, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("player preview route must not exist, status = %d body=%s", rec.Code, rec.Body.String())
	}
	// Empty reason fails closed with an audit trail, on the racing route too.
	rec = env.admin(t, http.MethodPost, gameVaultPath("racing", "racing-peek"),
		previewRequestBody(gameVaultPassword, ""))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty reason = %d body=%s", rec.Code, rec.Body.String())
	}
	if audits := env.vaultAudits(t, "racing-peek", "invalid_request"); audits != 1 {
		t.Fatalf("invalid_request audits = %d, want 1", audits)
	}
}

// TestRacingVaultPreviewAvailabilityBranches keeps the racing route aligned with
// the aviator one on the unconfigured, locked and unmounted vault cases.
func TestRacingVaultPreviewAvailabilityBranches(t *testing.T) {
	unconfigured := newGameAdminEnv(t, gameAdminSetup{vaultPassword: ""})
	unconfigured.createAdminRound(t, "racing", "racing-nocfg", liveGameRound())
	rec := unconfigured.admin(t, http.MethodPost, gameVaultPath("racing", "racing-nocfg"),
		previewRequestBody("anything", "verification"))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured vault = %d body=%s, want 503", rec.Code, rec.Body.String())
	}
	if code, _, _ := decodeError(t, rec); code != "VAULT_NOT_CONFIGURED" {
		t.Fatalf("code = %q, want VAULT_NOT_CONFIGURED", code)
	}

	locked := newGameAdminEnv(t, gameAdminSetup{vaultPassword: gameVaultPassword, maxAttempts: 1})
	locked.createAdminRound(t, "racing", "racing-locked", liveGameRound())
	if rec = locked.admin(t, http.MethodPost, gameVaultPath("racing", "racing-locked"),
		previewRequestBody("wrong", "first attempt")); rec.Code != http.StatusUnauthorized {
		t.Fatalf("first wrong password = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = locked.admin(t, http.MethodPost, gameVaultPath("racing", "racing-locked"),
		previewRequestBody(gameVaultPassword, "second attempt"))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("locked vault = %d body=%s, want 429", rec.Code, rec.Body.String())
	}

	bare := newGameAdminEnv(t, gameAdminSetup{withoutVault: true})
	bare.createAdminRound(t, "racing", "racing-novault", liveGameRound())
	rec = bare.admin(t, http.MethodPost, gameVaultPath("racing", "racing-novault"),
		previewRequestBody(gameVaultPassword, "no vault"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("preview without a vault = %d body=%s, want 404", rec.Code, rec.Body.String())
	}
}
