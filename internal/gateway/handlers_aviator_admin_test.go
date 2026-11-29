package gateway

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"bcgame/internal/api"
	"bcgame/internal/aviator"
	"bcgame/internal/draw"
	"bcgame/internal/racing"
)

// Shared fixtures for the Aviator and Lucky Racing operator routes. The vault
// password is deliberately separate from the admin bearer token: the whole point
// of the preview is that holding the session credential is not enough.
const (
	gameVaultPassword = "game-round-vault-secret"
	gameAdminToken    = "game-round-admin-token"
	gameAdminActor    = "game-round-admin"
)

type gameAdminEnv struct {
	*testEnv
	draws   *draw.Store
	vault   *draw.Vault
	wallet  *gameHandlerWallet
	aviator *aviator.Service
	racing  *racing.Service
}

type gameAdminSetup struct {
	// vaultPassword is the independent peek password. The empty string keeps a
	// real, but unconfigured, vault so the route must answer 503.
	vaultPassword string
	maxAttempts   int
	// withoutVault skips the shared draw store entirely: the lifecycle routes
	// must still mount and the preview route must not exist at all.
	withoutVault bool
}

// newGameAdminEnv assembles the production-shaped gateway with the aviator and
// racing kernels plus the shared draw vault attached, exactly as cmd/gateway
// wires them, so every assertion below runs through the shipped routing table.
func newGameAdminEnv(t *testing.T, setup gameAdminSetup) gameAdminEnv {
	t.Helper()
	cfg := testConfig()
	cfg.AdminToken = gameAdminToken
	cfg.AdminActor = gameAdminActor
	env := newTestEnv(t, cfg)
	applyMigrations(t, env.ctx, env.gamePool,
		"../../db/game/migrations/014_aviator_racing.sql",
		"../../db/game/migrations/015_draws_table_queries.sql")
	draws, err := draw.NewStore(env.gamePool)
	if err != nil {
		t.Fatalf("draw store: %v", err)
	}
	out := gameAdminEnv{testEnv: env, draws: draws}
	wallet := &gameHandlerWallet{}
	out.wallet = wallet
	// Ten identical 8-byte samples: each sealed crash point is 1.98x, so a cashout
	// taken a moment after the bet is still in flight.
	crashRandom := make([]byte, 8*10)
	for i := range crashRandom {
		if i%8 == 0 {
			binary.BigEndian.PutUint64(crashRandom[i:i+8], (uint64(1)<<52)<<11)
		}
	}
	aviatorService, err := aviator.NewServiceWithRandom(env.gamePool, draws, wallet,
		bytes.NewReader(crashRandom), aviator.WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatalf("aviator service: %v", err)
	}
	racingService, err := racing.NewService(env.gamePool, wallet, racing.WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatalf("racing service: %v", err)
	}
	env.opts.Aviator = aviatorService
	env.opts.Racing = racingService
	out.aviator, out.racing = aviatorService, racingService
	if !setup.withoutVault {
		vault, err := draw.NewVault(draws, draw.VaultConfig{
			PasswordHash: setup.vaultPassword, MaxAttempts: setup.maxAttempts,
		})
		if err != nil {
			t.Fatalf("draw vault: %v", err)
		}
		env.opts.TableGameDraws = draws
		env.opts.TableGameVault = vault
		out.vault = vault
	}
	mux := http.NewServeMux()
	env.server.routes(mux, env.opts)
	env.server.handler = mux
	return out
}

func (e gameAdminEnv) admin(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return e.request(t, method, path, body, gameAdminToken, nil)
}

// gameAdminRoundSequence keeps every fixture round distinct: draws are unique on
// (tenant, game, table, period, round), so reusing one identity for a second
// round of the same game would fail on the constraint instead of on the route.
var gameAdminRoundSequence atomic.Int64

// createAdminRound drives a round through the operator route so the sealed
// result comes from production code paths instead of hand-written SQL.
func (e gameAdminEnv) createAdminRound(t *testing.T, game, roundID string, window gameRoundWindow) map[string]any {
	t.Helper()
	return e.createAdminRoundInTenant(t, game, "t1", roundID, window)
}

func (e gameAdminEnv) createAdminRoundInTenant(t *testing.T, game, tenantID, roundID string, window gameRoundWindow) map[string]any {
	t.Helper()
	period := 20261130 + gameAdminRoundSequence.Add(1)
	body := map[string]any{
		"id": roundID, "table_id": "ops-table-" + roundID + "-" + tenantID,
		"period_no": period, "round_no": period,
		"betting_opens_at": window.opens, "betting_closes_at": window.closes, "draw_at": window.drawsAt,
	}
	if game == "racing" {
		body["racer_count"] = 8
	}
	rec := e.admin(t, http.MethodPost, "/v1/admin/"+game+"/rounds?tenant_id="+tenantID, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %s round = %d body=%s", game, rec.Code, rec.Body.String())
	}
	return decodeData(t, rec)
}

type gameRoundWindow struct{ opens, closes, drawsAt time.Time }

func liveGameRound() gameRoundWindow {
	now := time.Now().UTC()
	return gameRoundWindow{opens: now.Add(-time.Hour), closes: now.Add(time.Hour), drawsAt: now.Add(2 * time.Hour)}
}

// closedGameRound is already past both deadlines, which is what the close and
// void transitions require for a round nobody staked on.
func closedGameRound() gameRoundWindow {
	now := time.Now().UTC()
	return gameRoundWindow{opens: now.Add(-3 * time.Hour), closes: now.Add(-time.Hour), drawsAt: now.Add(-time.Minute)}
}

// shortGameRound opens immediately, takes stakes for a few seconds and draws
// just after. A round that is both staked and settled has to be this one: the
// database trigger forbids re-timing a draw once it exists, precisely so an
// operator cannot move a deadline after bets are in, so the only honest way to
// reach the close/reveal/settle transitions is to let the round's own deadline
// arrive.
func shortGameRound() gameRoundWindow {
	now := time.Now().UTC()
	return gameRoundWindow{opens: now, closes: now.Add(5 * time.Second), drawsAt: now.Add(5300 * time.Millisecond)}
}

// awaitGameDeadline waits for the database clock, not the test clock, to pass a
// round's draw instant.
func (e gameAdminEnv) awaitGameDeadline(t *testing.T, roundID string) {
	t.Helper()
	limit := time.NewTimer(20 * time.Second)
	defer limit.Stop()
	for {
		var past bool
		if err := e.gamePool.QueryRow(e.ctx,
			`SELECT now() > draw_at FROM draws WHERE tenant_id='t1' AND id=$1`, roundID).Scan(&past); err != nil {
			t.Fatalf("check deadline for %s: %v", roundID, err)
		}
		if past {
			return
		}
		select {
		case <-limit.C:
			t.Fatalf("round %s never reached its draw instant", roundID)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (e gameAdminEnv) roundStatus(t *testing.T, roundID string) (status string, revealed bool) {
	t.Helper()
	status, revealed, err := e.roundStatusForTenant(e.ctx, "t1", roundID)
	if err != nil {
		t.Fatalf("read round %s: %v", roundID, err)
	}
	return status, revealed
}

func (e gameAdminEnv) roundStatusForTenant(ctx context.Context, tenantID, roundID string) (string, bool, error) {
	var status string
	var revealed bool
	err := e.gamePool.QueryRow(ctx,
		`SELECT status, revealed_at IS NOT NULL FROM draws WHERE tenant_id=$1 AND id=$2`, tenantID, roundID).
		Scan(&status, &revealed)
	return status, revealed, err
}

func toString(value any) string {
	text, _ := value.(string)
	return text
}

func (e gameAdminEnv) vaultAudits(t *testing.T, roundID, outcome string) int {
	t.Helper()
	return e.vaultAuditsInTenant(t, "t1", roundID, outcome)
}

// vaultAuditsInTenant counts the audit trail per book: an audit written under
// the wrong tenant is as useless as no audit at all.
func (e gameAdminEnv) vaultAuditsInTenant(t *testing.T, tenantID, roundID, outcome string) int {
	t.Helper()
	var count int
	if err := e.gamePool.QueryRow(e.ctx, `
		SELECT count(*) FROM draw_vault_audits
		WHERE tenant_id=$1 AND draw_id=$2 AND outcome=$3`, tenantID, roundID, outcome).Scan(&count); err != nil {
		t.Fatalf("count vault audits: %v", err)
	}
	return count
}

func (e gameAdminEnv) lastVaultAudit(t *testing.T, roundID string) (actor, outcome string) {
	t.Helper()
	if err := e.gamePool.QueryRow(e.ctx, `
		SELECT actor, outcome FROM draw_vault_audits
		WHERE tenant_id='t1' AND draw_id=$1 ORDER BY id DESC LIMIT 1`, roundID).Scan(&actor, &outcome); err != nil {
		t.Fatalf("read vault audit: %v", err)
	}
	return actor, outcome
}

func gameVaultPath(game, roundID string) string {
	return "/v1/admin/" + game + "/rounds/" + roundID + "/vault-preview?tenant_id=t1"
}

func previewRequestBody(password, reason string) map[string]any {
	return map[string]any{"password": password, "reason": reason}
}

// TestAviatorAdminRoutesRequireOperatorIdentity pins the fail-closed guard:
// without a server-installed identity the answer is 401, with an identity that
// the operator authoriser rejects it is 403, and never does an unauthorised call
// reach the kernel.
func TestAviatorAdminRoutesRequireOperatorIdentity(t *testing.T) {
	lifecyclePaths := []string{
		"/v1/admin/aviator/rounds",
		"/v1/admin/aviator/rounds/round-1/close",
		"/v1/admin/aviator/rounds/round-1/reveal",
		"/v1/admin/aviator/rounds/round-1/settle",
		"/v1/admin/aviator/rounds/round-1/void",
	}
	previewPath := "/v1/admin/aviator/rounds/round-1/vault-preview"
	anonymous := func(next http.Handler) http.Handler { return next }
	identified := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := api.WithIdentity(r.Context(), api.Identity{TenantID: "t1", UserID: "ops-1"})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
	emptyIdentity := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := api.WithIdentity(r.Context(), api.Identity{TenantID: "t1"})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
	authorized := func(next http.Handler) http.Handler {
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
		{"identity without tenant", emptyIdentity, nil, http.StatusUnauthorized},
		{"identity without operator permission", identified, func(*http.Request) bool { return false }, http.StatusForbidden},
		{"identity with operator permission", authorized, func(*http.Request) bool { return true }, http.StatusServiceUnavailable},
	} {
		mux := http.NewServeMux()
		if err := RegisterAviatorAdmin(mux, nil, AviatorAdminDeps{
			Authenticate: probe.authenticate, Authorize: probe.authorize,
			Draws: &draw.Store{}, Vault: &draw.Vault{},
		}); err != nil {
			t.Fatalf("%s: register: %v", probe.name, err)
		}
		guardPaths := append(append([]string{}, lifecyclePaths...), previewPath)
		// The granted case is only asserted on the lifecycle routes: the preview
		// route needs no kernel, so it answers with a vault error instead of 503,
		// and its own branches are covered against a real vault below.
		if probe.status == http.StatusServiceUnavailable {
			guardPaths = lifecyclePaths
		}
		for _, path := range guardPaths {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"reason":"ops","password":"x"}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != probe.status {
				t.Errorf("%s %s status = %d, want %d: %s", probe.name, path, rec.Code, probe.status, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "server_seed") || strings.Contains(rec.Body.String(), "result") {
				t.Errorf("%s %s leaked sealed material: %s", probe.name, path, rec.Body.String())
			}
		}
	}
}

// TestRegisterAviatorAdminFailsClosedWithoutOperatorMiddleware proves the
// operator routes can never be mounted unprotected: a deployment that forgets
// the admin authenticator gets an error, not an open lifecycle API.
func TestRegisterAviatorAdminFailsClosedWithoutOperatorMiddleware(t *testing.T) {
	if err := RegisterAviatorAdmin(nil, &aviator.Service{}, AviatorAdminDeps{}); err == nil {
		t.Fatal("nil mux must be rejected")
	}
	if err := RegisterAviatorAdmin(http.NewServeMux(), &aviator.Service{}, AviatorAdminDeps{}); err == nil {
		t.Fatal("aviator admin routes must require the admin authenticator")
	}
	authenticate := func(next http.Handler) http.Handler { return next }
	// A lifecycle-only mount stays legal: the vault preview is what needs the
	// draw store and vault, not the round transitions.
	if err := RegisterAviatorAdmin(http.NewServeMux(), &aviator.Service{}, AviatorAdminDeps{Authenticate: authenticate}); err != nil {
		t.Fatalf("lifecycle-only mount: %v", err)
	}
}

// TestAviatorAdminRoundLifecycleDrivesSealedRound walks the whole operator
// lifecycle through the production routing table: create, close, reveal, settle,
// and a separately voided round.
func TestAviatorAdminRoundLifecycleDrivesSealedRound(t *testing.T) {
	env := newGameAdminEnv(t, gameAdminSetup{vaultPassword: gameVaultPassword})
	// The player is set up first, because the round below has a real deadline:
	// registering and funding a wallet costs seconds that the staking window
	// should not have to absorb.
	token, userID := env.registerAndLogin(t, "aviator_ops_player", "Str0ng!Passw0rd")
	env.fundWallet(t, "t1", userID, "CNY", 100_000)
	round := env.createAdminRound(t, "aviator", "aviator-ops", shortGameRound())
	if round["status"] != "betting_open" || round["game_id"] != aviator.GameID || round["commitment"] == "" {
		t.Fatalf("unexpected created round: %v", round)
	}
	body, _ := json.Marshal(round)
	for _, leaked := range []string{`"result"`, `"server_seed"`, `"nonce"`, `"crash_point_bps"`} {
		if bytes.Contains(body, []byte(leaked)) {
			t.Fatalf("admin create leaked sealed material %s: %s", leaked, body)
		}
	}
	if _, ok := round["tenant_id"]; !ok {
		t.Fatalf("created round lost its tenant: %v", round)
	}
	if round["tenant_id"] != "t1" {
		t.Fatalf("tenant injection failed: %v", round)
	}

	// Identity must come from the server: a body-carried tenant or actor is a
	// schema error, not a silently honoured override.
	forged := map[string]any{"id": "aviator-forged", "table_id": "ops-table", "period_no": 1, "round_no": 1,
		"racer_count": 8, "betting_opens_at": time.Now().UTC().Add(-time.Hour),
		"betting_closes_at": time.Now().UTC().Add(time.Hour), "draw_at": time.Now().UTC().Add(2 * time.Hour)}
	delete(forged, "racer_count")
	for _, extra := range []string{`"tenant_id":"t9"`, `"actor":"forged-actor"`} {
		rec := env.admin(t, http.MethodPost, "/v1/admin/aviator/rounds?tenant_id=t1",
			json.RawMessage(strings.TrimSuffix(mustJSON(t, forged), "}")+","+extra+"}"))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("forged field %s status = %d, want 400: %s", extra, rec.Code, rec.Body.String())
		}
	}

	// The player-facing lifecycle paths stay unmounted, so a player session can
	// never close, reveal, settle or void a round.
	for _, path := range []string{
		"/v1/aviator/rounds", "/v1/aviator/rounds/aviator-ops/close",
		"/v1/aviator/rounds/aviator-ops/reveal", "/v1/aviator/rounds/aviator-ops/settle",
		"/v1/aviator/rounds/aviator-ops/void", "/v1/aviator/rounds/aviator-ops/vault-preview",
	} {
		rec := env.request(t, http.MethodPost, path, map[string]any{"reason": "player probe"}, token, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("player lifecycle route %s must not exist, status = %d body=%s", path, rec.Code, rec.Body.String())
		}
	}
	// And the admin paths reject a player bearer token outright.
	for _, path := range []string{
		"/v1/admin/aviator/rounds/aviator-ops/close", "/v1/admin/aviator/rounds/aviator-ops/reveal",
		"/v1/admin/aviator/rounds/aviator-ops/settle", "/v1/admin/aviator/rounds/aviator-ops/void",
		gameVaultPath("aviator", "aviator-ops"),
	} {
		rec := env.request(t, http.MethodPost, path, map[string]any{"reason": "player probe"}, token, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("player on %s status = %d, want 401: %s", path, rec.Code, rec.Body.String())
		}
	}

	// A placed bet, taken while the game is still switched on.
	betRec := env.request(t, http.MethodPost, "/v1/aviator/rounds/aviator-ops/bets",
		map[string]any{"amount_minor": 10_000, "currency": "CNY"}, token,
		map[string]string{"Idempotency-Key": "aviator-ops-bet"})
	if betRec.Code != http.StatusCreated {
		t.Fatalf("player bet = %d body=%s", betRec.Code, betRec.Body.String())
	}
	bet := decodeData(t, betRec)
	betID, _ := bet["id"].(string)
	if betID == "" {
		t.Fatalf("bet has no id: %v", bet)
	}

	// The operational switch may refuse *new* stakes, but it must never strand a
	// placed bet: cashout, settlement and refund stay available.
	if _, err := env.catalog.SetAccepting(env.ctx, "t1", aviator.GameID, false, gameAdminActor); err != nil {
		t.Fatalf("switch aviator off: %v", err)
	}
	cashout := env.request(t, http.MethodPost, "/v1/aviator/bets/"+betID+"/cashout", nil, token, nil)
	if cashout.Code != http.StatusOK {
		t.Fatalf("cashout with the switch off = %d body=%s", cashout.Code, cashout.Body.String())
	}
	if decodeData(t, cashout)["status"] != "cashed_out" {
		t.Fatalf("cashout did not complete: %v", decodeData(t, cashout))
	}

	// Advance the sealed window past its deadline so the operator can close it.
	env.awaitGameDeadline(t, "aviator-ops")
	rec := env.admin(t, http.MethodPost, "/v1/admin/aviator/rounds/aviator-ops/close?tenant_id=t1", nil)
	if rec.Code != http.StatusOK || decodeData(t, rec)["status"] != "betting_closed" {
		t.Fatalf("admin close = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = env.admin(t, http.MethodPost, "/v1/admin/aviator/rounds/aviator-ops/reveal?tenant_id=t1", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin reveal = %d body=%s", rec.Code, rec.Body.String())
	}
	revealed := decodeData(t, rec)
	if revealed["status"] != "result_published" || revealed["crash_point_bps"] != float64(19_800) {
		t.Fatalf("unexpected revealed round: %v", revealed)
	}
	// Settlement still runs with the game switched off: the switch is an
	// acceptance gate, not a payout gate.
	rec = env.admin(t, http.MethodPost, "/v1/admin/aviator/rounds/aviator-ops/settle?tenant_id=t1", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin settle = %d body=%s", rec.Code, rec.Body.String())
	}
	if decodeData(t, rec)["settled"] != float64(1) {
		t.Fatalf("settled stats = %v, want 1", decodeData(t, rec))
	}
	if status, _ := env.roundStatus(t, "aviator-ops"); status != "settled" {
		t.Fatalf("round status = %s, want settled", status)
	}

	// A settled round can no longer be voided, but an unrevealed one can.
	env.createAdminRound(t, "aviator", "aviator-void", closedGameRound())
	rec = env.admin(t, http.MethodPost, "/v1/admin/aviator/rounds/aviator-void/close?tenant_id=t1", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("void round close = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = env.admin(t, http.MethodPost, "/v1/admin/aviator/rounds/aviator-void/void?tenant_id=t1",
		map[string]any{"reason": "operator void"})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin void = %d body=%s", rec.Code, rec.Body.String())
	}
	if voided := decodeData(t, rec); voided["status"] != "voided" || voided["void_reason"] != "operator void" {
		t.Fatalf("unexpected voided round: %v", voided)
	}
	rec = env.admin(t, http.MethodPost, "/v1/admin/aviator/rounds/aviator-ops/void?tenant_id=t1",
		map[string]any{"reason": "too late"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("voiding a settled round = %d body=%s, want 409", rec.Code, rec.Body.String())
	}
	// A void without a reason is refused by the kernel, not silently accepted.
	env.createAdminRound(t, "aviator", "aviator-void-reason", liveGameRound())
	rec = env.admin(t, http.MethodPost, "/v1/admin/aviator/rounds/aviator-void-reason/void?tenant_id=t1",
		map[string]any{"reason": "  ", "actor": "forged"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("void with a forged actor = %d body=%s, want 400", rec.Code, rec.Body.String())
	}
}

// TestPlayerRegistrarsCannotMountOperatorRoutes is the other half of the move:
// the player-facing registrars keep their signature, but an authoriser handed to
// them is an assembly error, because the player session middleware can only ever
// prove that the caller is *a* player.
func TestPlayerRegistrarsCannotMountOperatorRoutes(t *testing.T) {
	authoriser := func(*http.Request) bool { return true }
	for _, probe := range []struct {
		name string
		run  func(*http.ServeMux)
	}{
		{"aviator", func(mux *http.ServeMux) { RegisterAviator(mux, &aviator.Service{}, nil, authoriser) }},
		{"racing", func(mux *http.ServeMux) { RegisterRacing(mux, &racing.Service{}, nil, authoriser) }},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: a player registrar still accepted an operator authoriser", probe.name)
				}
			}()
			probe.run(http.NewServeMux())
		}()
	}
	// Passing nil, which is what the production assembly does, stays quiet.
	for _, probe := range []func(*http.ServeMux){
		func(mux *http.ServeMux) { RegisterAviator(mux, &aviator.Service{}, nil, nil) },
		func(mux *http.ServeMux) { RegisterRacing(mux, &racing.Service{}, nil, nil) },
	} {
		probe(http.NewServeMux())
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// TestAviatorVaultPreviewRevealsSealedResultForWholeBettingCycle is the product
// requirement: the backoffice can check the outcome before publishing it, at any
// point of the betting cycle, with an independent password, and it changes
// nothing.
func TestAviatorVaultPreviewRevealsSealedResultForWholeBettingCycle(t *testing.T) {
	env := newGameAdminEnv(t, gameAdminSetup{vaultPassword: gameVaultPassword})
	// Players get no preview surface at all, and the miss leaves no audit trail.
	// The session is created before the round, whose deadline is real.
	token, _ := env.registerAndLogin(t, "aviator_peek_player", "Str0ng!Passw0rd")
	round := env.createAdminRound(t, "aviator", "aviator-peek", shortGameRound())
	if round["status"] != "betting_open" {
		t.Fatalf("round is not open for betting: %v", round)
	}

	rec := env.request(t, http.MethodPost, "/v1/aviator/rounds/aviator-peek/vault-preview",
		previewRequestBody(gameVaultPassword, "player probe"), token, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("player preview route must not exist, status = %d body=%s", rec.Code, rec.Body.String())
	}
	if audits := env.vaultAudits(t, "aviator-peek", "success"); audits != 0 {
		t.Fatalf("player probe audits = %d, want 0", audits)
	}
	// A wrong admin token is refused before the vault is consulted.
	rec = env.request(t, http.MethodPost, gameVaultPath("aviator", "aviator-peek"),
		previewRequestBody(gameVaultPassword, "wrong bearer"), "not-the-admin-token", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong admin token = %d body=%s", rec.Code, rec.Body.String())
	}

	// Reason is mandatory: an unexplained peek fails closed and stays on record.
	rec = env.admin(t, http.MethodPost, gameVaultPath("aviator", "aviator-peek"),
		previewRequestBody(gameVaultPassword, "   "))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("blank reason = %d body=%s", rec.Code, rec.Body.String())
	}
	if audits := env.vaultAudits(t, "aviator-peek", "invalid_request"); audits != 1 {
		t.Fatalf("invalid_request audits = %d, want 1", audits)
	}

	// The independent password is separate from the admin bearer.
	rec = env.admin(t, http.MethodPost, gameVaultPath("aviator", "aviator-peek"),
		previewRequestBody("wrong-password", "verification"))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong vault password = %d body=%s", rec.Code, rec.Body.String())
	}
	if code, _, _ := decodeError(t, rec); code != "VAULT_AUTH_FAILED" {
		t.Fatalf("wrong vault password code = %q", code)
	}

	// The client cannot choose who the audit blames.
	rec = env.admin(t, http.MethodPost, gameVaultPath("aviator", "aviator-peek"),
		json.RawMessage(`{"password":"`+gameVaultPassword+`","reason":"verification","actor":"forged-actor"}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("forged actor = %d body=%s, want 400", rec.Code, rec.Body.String())
	}

	// A missing round is a 404, never an empty preview.
	rec = env.admin(t, http.MethodPost, gameVaultPath("aviator", "does-not-exist"),
		previewRequestBody(gameVaultPassword, "verification"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown round = %d body=%s", rec.Code, rec.Body.String())
	}

	// The peek itself, while betting is still open.
	rec = env.admin(t, http.MethodPost, gameVaultPath("aviator", "aviator-peek"),
		previewRequestBody(gameVaultPassword, "verify the crash point"))
	if rec.Code != http.StatusOK {
		t.Fatalf("vault preview = %d body=%s", rec.Code, rec.Body.String())
	}
	preview := decodeData(t, rec)
	if preview["server_seed"] == "" || preview["nonce"] == "" || preview["commitment"] != round["commitment"] {
		t.Fatalf("preview did not reveal the committed seed material: %v", preview)
	}
	sealed, _ := preview["result"].(string)
	if !strings.Contains(sealed, "19800") {
		t.Fatalf("preview result = %q, want the sealed crash point", sealed)
	}
	watermark, _ := preview["watermark"].(map[string]any)
	if watermark["ttl_seconds"] != float64(60) || watermark["text"] == "" {
		t.Fatalf("unexpected watermark: %v", watermark)
	}
	if preview["status"] != "betting_open" {
		t.Fatalf("preview mutated the round status to %v", preview["status"])
	}
	// Nothing about the round moved: still open, still unrevealed.
	status, revealed := env.roundStatus(t, "aviator-peek")
	if status != "betting_open" || revealed {
		t.Fatalf("round moved during preview: status=%s revealed=%v", status, revealed)
	}
	if actor, outcome := env.lastVaultAudit(t, "aviator-peek"); actor != gameAdminActor || outcome != "success" {
		t.Fatalf("vault audit actor/outcome = %q/%q, want %q/success", actor, outcome, gameAdminActor)
	}

	// The peek is read-only, so players still see the safe projection.
	rec = env.request(t, http.MethodGet, "/v1/aviator/rounds/aviator-peek", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("player round = %d body=%s", rec.Code, rec.Body.String())
	}
	if playerBody := rec.Body.String(); strings.Contains(playerBody, "server_seed") ||
		strings.Contains(playerBody, "crash_point_bps") || strings.Contains(playerBody, `"result"`) {
		t.Fatalf("player round leaked the sealed result: %s", playerBody)
	}

	// The whole betting cycle stays peekable, including after the deadline and
	// after publication.
	env.awaitGameDeadline(t, "aviator-peek")
	if rec = env.admin(t, http.MethodPost, "/v1/admin/aviator/rounds/aviator-peek/close?tenant_id=t1", nil); rec.Code != http.StatusOK {
		t.Fatalf("close = %d body=%s", rec.Code, rec.Body.String())
	}
	for _, path := range []string{gameVaultPath("aviator", "aviator-peek")} {
		rec = env.admin(t, http.MethodPost, path, previewRequestBody(gameVaultPassword, "post-close verification"))
		if rec.Code != http.StatusOK {
			t.Fatalf("preview after close = %d body=%s", rec.Code, rec.Body.String())
		}
		if decodeData(t, rec)["status"] != "betting_closed" {
			t.Fatalf("preview after close changed the round: %v", decodeData(t, rec))
		}
	}
	rec = env.admin(t, http.MethodPost, "/v1/admin/aviator/rounds/aviator-peek/reveal?tenant_id=t1", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("reveal = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = env.admin(t, http.MethodPost, gameVaultPath("aviator", "aviator-peek"),
		previewRequestBody(gameVaultPassword, "post-reveal verification"))
	if rec.Code != http.StatusOK {
		t.Fatalf("preview after reveal = %d body=%s", rec.Code, rec.Body.String())
	}
	published, _ := decodeData(t, rec)["result"].(string)
	if published != sealed {
		t.Fatalf("preview result %q differs from the published result %q", published, sealed)
	}
	// An empty password is a bad request to the vault, never a bypass.
	rec = env.admin(t, http.MethodPost, gameVaultPath("aviator", "aviator-peek"),
		previewRequestBody("", "no password supplied"))
	if rec.Code != http.StatusBadRequest && rec.Code != http.StatusUnauthorized {
		t.Fatalf("empty password = %d body=%s", rec.Code, rec.Body.String())
	}
}

// TestAviatorVaultPreviewRejectsForeignRoundsAndMissingVaults covers the
// isolation and availability branches: a racing round must never be readable
// through the aviator route, an unconfigured vault answers 503, a locked vault
// answers 429, and a deployment without a vault has no route at all.
func TestAviatorVaultPreviewRejectsForeignRoundsAndMissingVaults(t *testing.T) {
	env := newGameAdminEnv(t, gameAdminSetup{vaultPassword: gameVaultPassword})
	// Seed a real lucky-racing round through its own operator route.
	if round := env.createAdminRound(t, "racing", "racing-foreign", liveGameRound()); round["game_id"] != racing.GameID {
		t.Fatalf("racing round game_id = %v, want %q", round["game_id"], racing.GameID)
	}
	rec := env.admin(t, http.MethodPost, gameVaultPath("aviator", "racing-foreign"),
		previewRequestBody(gameVaultPassword, "cross-game probe"))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("cross-game preview = %d body=%s, want 422", rec.Code, rec.Body.String())
	}
	if code, _, _ := decodeError(t, rec); code != api.CodeValidationFailed {
		t.Fatalf("cross-game code = %q", code)
	}
	// The rejection happens before the vault is consulted, so nothing is logged
	// or counted against the lockout budget.
	for _, outcome := range []string{"success", "invalid_password", "invalid_request", "locked"} {
		if audits := env.vaultAudits(t, "racing-foreign", outcome); audits != 0 {
			t.Fatalf("cross-game %s audits = %d, want 0", outcome, audits)
		}
	}
	// The owning game still can read it.
	if rec = env.admin(t, http.MethodPost, gameVaultPath("racing", "racing-foreign"),
		previewRequestBody(gameVaultPassword, "own game probe")); rec.Code != http.StatusOK {
		t.Fatalf("own-game preview = %d body=%s", rec.Code, rec.Body.String())
	}
	// Registering a half-configured vault must be refused outright: a preview
	// route that can authenticate but cannot read would be worse than none.
	for name, deps := range map[string]AviatorAdminDeps{
		"vault without draw store": {
			Authenticate: func(next http.Handler) http.Handler { return next }, Vault: env.vault,
		},
		"draw store without vault": {
			Authenticate: func(next http.Handler) http.Handler { return next }, Draws: env.draws,
		},
	} {
		if err := RegisterAviatorAdmin(http.NewServeMux(), &aviator.Service{}, deps); err == nil {
			t.Errorf("%s: partial vault configuration was accepted", name)
		}
	}
	if err := RegisterAviatorAdmin(http.NewServeMux(), &aviator.Service{}, AviatorAdminDeps{
		Authenticate: func(next http.Handler) http.Handler { return next },
	}); err != nil {
		t.Fatalf("lifecycle-only mount: %v", err)
	}
}

func TestAviatorVaultPreviewAvailabilityBranches(t *testing.T) {
	t.Run("unconfigured vault", func(t *testing.T) {
		env := newGameAdminEnv(t, gameAdminSetup{vaultPassword: ""})
		env.createAdminRound(t, "aviator", "aviator-nocfg", liveGameRound())
		rec := env.admin(t, http.MethodPost, gameVaultPath("aviator", "aviator-nocfg"),
			previewRequestBody("anything", "verification"))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("unconfigured vault = %d body=%s, want 503", rec.Code, rec.Body.String())
		}
		if code, _, _ := decodeError(t, rec); code != "VAULT_NOT_CONFIGURED" {
			t.Fatalf("code = %q, want VAULT_NOT_CONFIGURED", code)
		}
		if audits := env.vaultAudits(t, "aviator-nocfg", "not_configured"); audits != 1 {
			t.Fatalf("not_configured audits = %d, want 1", audits)
		}
	})
	t.Run("locked vault", func(t *testing.T) {
		env := newGameAdminEnv(t, gameAdminSetup{vaultPassword: gameVaultPassword, maxAttempts: 1})
		env.createAdminRound(t, "aviator", "aviator-locked", liveGameRound())
		rec := env.admin(t, http.MethodPost, gameVaultPath("aviator", "aviator-locked"),
			previewRequestBody("wrong-password", "first attempt"))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("first wrong password = %d body=%s", rec.Code, rec.Body.String())
		}
		// Even the correct password is refused while the lockout is active.
		rec = env.admin(t, http.MethodPost, gameVaultPath("aviator", "aviator-locked"),
			previewRequestBody(gameVaultPassword, "second attempt"))
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("locked vault = %d body=%s, want 429", rec.Code, rec.Body.String())
		}
		if code, _, _ := decodeError(t, rec); code != "VAULT_LOCKED" {
			t.Fatalf("code = %q, want VAULT_LOCKED", code)
		}
		if audits := env.vaultAudits(t, "aviator-locked", "locked"); audits != 1 {
			t.Fatalf("locked audits = %d, want 1", audits)
		}
		if status, revealed := env.roundStatus(t, "aviator-locked"); status != "betting_open" || revealed {
			t.Fatalf("locked round moved: status=%s revealed=%v", status, revealed)
		}
	})
	t.Run("no vault mounted", func(t *testing.T) {
		env := newGameAdminEnv(t, gameAdminSetup{withoutVault: true})
		round := env.createAdminRound(t, "aviator", "aviator-novault", liveGameRound())
		if round["status"] != "betting_open" {
			t.Fatalf("lifecycle routes must work without a vault: %v", round)
		}
		rec := env.admin(t, http.MethodPost, gameVaultPath("aviator", "aviator-novault"),
			previewRequestBody(gameVaultPassword, "no vault"))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("preview without a vault = %d body=%s, want 404", rec.Code, rec.Body.String())
		}
	})
}

// TestAviatorVaultPreviewIsScopedToTheAdminTenant proves the preview reads only
// the tenant the admin middleware injected. draws.id is a global primary key, so
// each book owns a distinct round id and isolation is proven in both directions:
// the owned round answers with its own commitment, the other book's round is a
// 404 rather than a foreign read or an empty preview.
func TestAviatorVaultPreviewIsScopedToTheAdminTenant(t *testing.T) {
	env := newGameAdminEnv(t, gameAdminSetup{vaultPassword: gameVaultPassword})
	owned := map[string]string{"t1": "scoped-round-t1", "t2": "scoped-round-t2"}
	foreign := map[string]string{"t1": "scoped-round-t2", "t2": "scoped-round-t1"}
	commitments := make(map[string]string, len(owned))
	for tenantID, roundID := range owned {
		created := env.createAdminRoundInTenant(t, "aviator", tenantID, roundID, liveGameRound())
		commitments[tenantID] = toString(created["commitment"])
		if commitments[tenantID] == "" {
			t.Fatalf("tenant %s sealed no commitment: %v", tenantID, created)
		}
	}
	if commitments["t1"] == commitments["t2"] {
		t.Fatalf("both tenants sealed the same commitment: %v", commitments)
	}
	for tenantID, roundID := range owned {
		path := func(id string) string {
			return "/v1/admin/aviator/rounds/" + id + "/vault-preview?tenant_id=" + tenantID
		}
		rec := env.admin(t, http.MethodPost, path(roundID),
			previewRequestBody(gameVaultPassword, "tenant isolation check"))
		if rec.Code != http.StatusOK {
			t.Fatalf("tenant %s preview = %d body=%s", tenantID, rec.Code, rec.Body.String())
		}
		preview := decodeData(t, rec)
		if got := toString(preview["commitment"]); got != commitments[tenantID] {
			t.Fatalf("tenant %s preview commitment = %s, want %s: the read crossed tenants",
				tenantID, got, commitments[tenantID])
		}
		if got := toString(preview["tenant_id"]); got != tenantID {
			t.Fatalf("preview reported tenant %s, want %s", got, tenantID)
		}
		// The audit row has to carry the same tenant as the peek, or a review of
		// who read what would be attributed to the wrong book.
		if audits := env.vaultAuditsInTenant(t, tenantID, roundID, "success"); audits != 1 {
			t.Fatalf("tenant %s success audits = %d, want 1", tenantID, audits)
		}
		if audits := env.vaultAuditsInTenant(t, otherTenant(tenantID), roundID, "success"); audits != 0 {
			t.Fatalf("the peek also audited another tenant: %d rows", audits)
		}
		// The other book's round is invisible to this one.
		rec = env.admin(t, http.MethodPost, path(foreign[tenantID]),
			previewRequestBody(gameVaultPassword, "cross-tenant probe"))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("cross-tenant preview for %s = %d body=%s, want 404",
				tenantID, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "server_seed") || strings.Contains(rec.Body.String(), "commitment") {
			t.Fatalf("cross-tenant probe leaked sealed material: %s", rec.Body.String())
		}
		// A cross-tenant miss must not spend the real owner's lockout budget.
		if audits := env.vaultAuditsInTenant(t, tenantID, foreign[tenantID], "invalid_password"); audits != 0 {
			t.Fatalf("cross-tenant miss recorded %d invalid_password audits, want 0", audits)
		}
		// The lifecycle routes are scoped the same way. The owned round is still
		// betting_open (a preview is a pure read), so closing it as the other
		// tenant has to fail on ownership, not on the betting deadline.
		rec = env.admin(t, http.MethodPost,
			"/v1/admin/aviator/rounds/"+roundID+"/close?tenant_id="+tenantID, nil)
		if rec.Code != http.StatusConflict {
			t.Fatalf("same-tenant close before the deadline = %d body=%s, want 409",
				rec.Code, rec.Body.String())
		}
		rec = env.admin(t, http.MethodPost,
			"/v1/admin/aviator/rounds/"+roundID+"/close?tenant_id="+otherTenant(tenantID), nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("cross-tenant close = %d body=%s, want 404", rec.Code, rec.Body.String())
		}
		if _, revealed, err := env.roundStatusForTenant(env.ctx, tenantID, roundID); err != nil {
			t.Fatal(err)
		} else if revealed {
			t.Fatal("a cross-tenant probe revealed the round")
		}
	}
}

func otherTenant(tenantID string) string {
	if tenantID == "t1" {
		return "t2"
	}
	return "t1"
}
