package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"bcgame/internal/admin"
	"bcgame/internal/api"
	"bcgame/internal/draw"
	"bcgame/internal/tablegame"
)

type tableGameTestAPI struct {
	t       *testing.T
	env     *testEnv
	handler http.Handler
	token   string
	userID  string
}

func newTableGameTestAPI(t *testing.T) *tableGameTestAPI {
	t.Helper()
	env := newTestEnv(t, testConfig())
	drawStore, err := draw.NewStore(env.gamePool, env.gameSchema)
	if err != nil {
		t.Fatal(err)
	}
	vault, err := draw.NewVault(drawStore, draw.VaultConfig{PasswordHash: "vault-password"})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	deps := TableGameDependencies{
		Rounds:        tablegame.NewStore(env.gamePool, tablegame.WithGameCatalog(env.catalog), tablegame.WithBetPolicy(env.server.responsible)),
		Ledger:        env.ledger,
		Draws:         drawStore,
		Vault:         vault,
		DefaultTenant: "t1",
		AdminAuthenticate: func(next http.Handler) http.Handler {
			return admin.Authenticate("table-admin-token", "table-ops", next)
		},
	}
	Register(mux, deps)
	token, userID := env.registerAndLogin(t, "table_player", "password-123")
	return &tableGameTestAPI{t: t, env: env, handler: mux, token: token, userID: userID}
}

func (a *tableGameTestAPI) request(method, path string, body any, headers map[string]string) *httptest.ResponseRecorder {
	a.t.Helper()
	var raw []byte
	if body != nil {
		var err error
		raw, err = json.Marshal(body)
		if err != nil {
			a.t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	req = req.WithContext(api.WithIdentity(req.Context(), api.Identity{TenantID: "t1", UserID: a.userID}))
	rec := httptest.NewRecorder()
	a.handler.ServeHTTP(rec, req)
	return rec
}

func (a *tableGameTestAPI) adminRequest(method, path string, body any) *httptest.ResponseRecorder {
	a.t.Helper()
	var raw []byte
	if body != nil {
		var err error
		raw, err = json.Marshal(body)
		if err != nil {
			a.t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer table-admin-token")
	rec := httptest.NewRecorder()
	a.handler.ServeHTTP(rec, req)
	return rec
}

func (a *tableGameTestAPI) seedTable(tableID, gameID string) {
	a.t.Helper()
	if _, err := a.env.gamePool.Exec(a.env.ctx, `
		INSERT INTO game_catalog (tenant_id, game_id, name, category, rule_version, asset_key, sort_order)
		VALUES ('t1', $1, $1, 'table', '1.0.0', $1, 1)
		ON CONFLICT (tenant_id, game_id) DO NOTHING`, gameID); err != nil {
		a.t.Fatal(err)
	}
	if _, err := a.env.gamePool.Exec(a.env.ctx, `
		INSERT INTO game_tables (id, tenant_id, game_id, currency, min_bet_minor, max_bet_minor, status)
		VALUES ($1, 't1', $2, 'CNY', 100, 1000000, 1)`, tableID, gameID); err != nil {
		a.t.Fatal(err)
	}
}

func (a *tableGameTestAPI) createRound(prefix, tableID, gameID string, roundNo int64, lockAt time.Time) map[string]any {
	a.t.Helper()
	path := fmt.Sprintf("%s/tables/%s/rounds", prefix, tableID)
	openedAt := time.Now().Add(-time.Minute)
	if !lockAt.After(openedAt) {
		openedAt = lockAt.Add(-time.Minute)
	}
	adminPrefix := "/v1/admin/table-games/" + strings.TrimPrefix(prefix, "/v1/")
	rec := a.adminRequest(http.MethodPost, adminPrefix+fmt.Sprintf("/tables/%s/rounds?tenant_id=t1", tableID), map[string]any{
		"game_id": gameID, "round_no": roundNo, "opened_at": openedAt, "lock_at": lockAt,
	})
	if rec.Code != http.StatusCreated {
		a.t.Fatalf("create %s status = %d body=%s", path, rec.Code, rec.Body.String())
	}
	return decodeData(a.t, rec)
}

func assertSafeTableRound(t *testing.T, data map[string]any) {
	t.Helper()
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(fmt.Sprint(data["commitment"])) {
		t.Fatalf("commitment = %#v, want HMAC-SHA256 hex", data["commitment"])
	}
	if data["status"] == nil || data["status"] == "" {
		t.Fatalf("status missing: %#v", data)
	}
	for _, key := range []string{"result", "draw", "outcome", "cards", "server_seed", "nonce", "winner"} {
		if _, ok := data[key]; ok {
			t.Fatalf("safe round leaked %q: %#v", key, data)
		}
	}
}

func TestBaccaratRoundKeepsCommittedResultPrivateUntilLock(t *testing.T) {
	a := newTableGameTestAPI(t)
	a.seedTable("table-speed", "speed-baccarat")
	a.env.fundWallet(t, "t1", a.userID, "CNY", 100000)

	created := a.createRound("/v1/baccarat", "table-speed", "speed-baccarat", 1, time.Now().Add(time.Hour))
	assertSafeTableRound(t, created)
	roundID := fmt.Sprint(created["id"])
	if created["game_id"] != "speed-baccarat" {
		t.Fatalf("game_id = %#v, want configured skin", created["game_id"])
	}
	var sealed int
	if err := a.env.gamePool.QueryRow(a.env.ctx, `SELECT count(*) FROM draw_results WHERE draw_id=$1`, roundID).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if sealed != 1 {
		t.Fatalf("sealed draw rows = %d, want 1 at creation", sealed)
	}

	current := a.request(http.MethodGet, "/v1/baccarat/tables/table-speed/rounds/current", nil, nil)
	if current.Code != http.StatusOK {
		t.Fatalf("current status = %d body=%s", current.Code, current.Body.String())
	}
	assertSafeTableRound(t, decodeData(t, current))

	result := a.request(http.MethodGet, "/v1/baccarat/rounds/"+roundID+"/result", nil, nil)
	if result.Code != http.StatusOK {
		t.Fatalf("early result status = %d body=%s", result.Code, result.Body.String())
	}
	assertSafeTableRound(t, decodeData(t, result))

	betBody := map[string]any{"selection": "player", "stake_minor": 1000}
	bet := a.request(http.MethodPost, "/v1/baccarat/rounds/"+roundID+"/bets", betBody, map[string]string{"Idempotency-Key": "baccarat-bet-1"})
	if bet.Code != http.StatusCreated {
		t.Fatalf("bet status = %d body=%s", bet.Code, bet.Body.String())
	}
	betID := fmt.Sprint(decodeData(t, bet)["bet_id"])
	again := a.request(http.MethodPost, "/v1/baccarat/rounds/"+roundID+"/bets", betBody, map[string]string{"Idempotency-Key": "baccarat-bet-1"})
	if again.Code != http.StatusCreated || fmt.Sprint(decodeData(t, again)["bet_id"]) != betID {
		t.Fatalf("idempotent bet = %d %s, want %s", again.Code, again.Body.String(), betID)
	}

	road := a.request(http.MethodGet, "/v1/baccarat/tables/table-speed/road", nil, nil)
	if road.Code != http.StatusOK {
		t.Fatalf("road status = %d body=%s", road.Code, road.Body.String())
	}
	if points := decodeData(t, road)["points"].([]any); len(points) != 0 {
		t.Fatalf("unsettled road = %#v, want no points", points)
	}

	previewPath := "/v1/admin/table-games/baccarat/rounds/" + roundID + "/preview?tenant_id=t1"
	denied := a.adminRequest(http.MethodPost, previewPath, map[string]any{
		"reason": "early audit", "password": "wrong",
	})
	if denied.Code != http.StatusUnauthorized {
		t.Fatalf("wrong vault password status = %d body=%s", denied.Code, denied.Body.String())
	}
	preview := a.adminRequest(http.MethodPost, previewPath, map[string]any{
		"reason": "early audit", "password": "vault-password",
	})
	if preview.Code != http.StatusOK {
		t.Fatalf("vault preview status = %d body=%s", preview.Code, preview.Body.String())
	}
	previewData := decodeData(t, preview)
	if fmt.Sprint(previewData["result"]) == "" || previewData["watermark"] == nil {
		t.Fatalf("vault preview = %#v, want watermarked result", previewData)
	}
	var actor, ip string
	if err := a.env.gamePool.QueryRow(a.env.ctx, `SELECT actor, ip FROM draw_vault_audits WHERE draw_id=$1 AND outcome='success'`, roundID).Scan(&actor, &ip); err != nil {
		t.Fatal(err)
	}
	if actor != "table-ops" || ip != "192.0.2.1" {
		t.Fatalf("vault audit actor/ip = %q/%q, want authenticated actor and client IP", actor, ip)
	}

	afterPreview := a.request(http.MethodGet, "/v1/baccarat/rounds/"+roundID+"/result", nil, nil)
	assertSafeTableRound(t, decodeData(t, afterPreview))
}

func TestBaccaratResultPublishesAndSettlesAfterLock(t *testing.T) {
	a := newTableGameTestAPI(t)
	a.seedTable("table-classic", "classic-baccarat")
	created := a.createRound("/v1/baccarat", "table-classic", "classic-baccarat", 1, time.Now().Add(-time.Minute))
	roundID := fmt.Sprint(created["id"])

	result := a.request(http.MethodGet, "/v1/baccarat/rounds/"+roundID+"/result", nil, nil)
	if result.Code != http.StatusOK {
		t.Fatalf("result status = %d body=%s", result.Code, result.Body.String())
	}
	data := decodeData(t, result)
	if data["status"] != "settled" || data["result"] == nil {
		t.Fatalf("published result = %#v, want settled result", data)
	}
	outcome, ok := data["result"].(map[string]any)
	if !ok || outcome["outcome"] == nil || outcome["draw"] == nil {
		t.Fatalf("result payload = %#v", data["result"])
	}
	if outcome["outcome"].(map[string]any)["winner"] == nil {
		t.Fatalf("outcome winner missing: %#v", outcome)
	}

	road := a.request(http.MethodGet, "/v1/baccarat/tables/table-classic/road", nil, nil)
	points := decodeData(t, road)["points"].([]any)
	if len(points) != 1 {
		t.Fatalf("road points = %#v, want one settled point", points)
	}
}

func TestDragonTigerRoundLifecycle(t *testing.T) {
	a := newTableGameTestAPI(t)
	a.seedTable("table-dragon-open", "dragon-tiger")
	a.env.fundWallet(t, "t1", a.userID, "CNY", 100000)
	created := a.createRound("/v1/dragon-tiger", "table-dragon-open", "dragon-tiger", 1, time.Now().Add(time.Hour))
	assertSafeTableRound(t, created)
	roundID := fmt.Sprint(created["id"])
	bet := a.request(http.MethodPost, "/v1/dragon-tiger/rounds/"+roundID+"/bets", map[string]any{
		"selection": "dragon", "stake_minor": 1000,
	}, map[string]string{"Idempotency-Key": "dragon-bet-1"})
	if bet.Code != http.StatusCreated {
		t.Fatalf("dragon bet status = %d body=%s", bet.Code, bet.Body.String())
	}
	early := a.request(http.MethodGet, "/v1/dragon-tiger/rounds/"+roundID+"/result", nil, nil)
	assertSafeTableRound(t, decodeData(t, early))

	a.seedTable("table-dragon-draw", "dragon-tiger")
	created = a.createRound("/v1/dragon-tiger", "table-dragon-draw", "dragon-tiger", 1, time.Now().Add(-time.Minute))
	roundID = fmt.Sprint(created["id"])
	result := a.request(http.MethodGet, "/v1/dragon-tiger/rounds/"+roundID+"/result", nil, nil)
	if result.Code != http.StatusOK {
		t.Fatalf("dragon result status = %d body=%s", result.Code, result.Body.String())
	}
	data := decodeData(t, result)
	payload, ok := data["result"].(map[string]any)
	if !ok || payload["outcome"].(map[string]any)["dragon_card"] == nil || payload["outcome"].(map[string]any)["tiger_card"] == nil {
		t.Fatalf("dragon result = %#v", data)
	}
	road := a.request(http.MethodGet, "/v1/dragon-tiger/tables/table-dragon-draw/road", nil, nil)
	if points := decodeData(t, road)["points"].([]any); len(points) != 1 {
		t.Fatalf("dragon road = %#v, want one point", points)
	}
}

func TestBaccaratSkinsShareFamilyAndTableGameMapping(t *testing.T) {
	a := newTableGameTestAPI(t)
	a.env.fundWallet(t, "t1", a.userID, "CNY", 1000000)
	for index, gameID := range []string{"baccarat", "speed-baccarat", "classic-baccarat", "lucky-baccarat"} {
		tableID := "table-skin-" + gameID
		a.seedTable(tableID, gameID)
		created := a.createRound("/v1/baccarat", tableID, gameID, int64(index+1), time.Now().Add(time.Hour))
		roundID := fmt.Sprint(created["id"])
		bet := a.request(http.MethodPost, "/v1/baccarat/rounds/"+roundID+"/bets", map[string]any{
			"selection": "tie", "stake_minor": 100,
		}, map[string]string{"Idempotency-Key": "skin-bet-" + gameID})
		if bet.Code != http.StatusCreated {
			t.Fatalf("%s bet status = %d body=%s", gameID, bet.Code, bet.Body.String())
		}
	}

	a.seedTable("table-wrong-family", "dragon-tiger")
	mismatch := a.adminRequest(http.MethodPost, "/v1/admin/table-games/baccarat/tables/table-wrong-family/rounds?tenant_id=t1", map[string]any{
		"game_id": "dragon-tiger", "round_no": 1, "lock_at": time.Now().Add(time.Hour),
	})
	if mismatch.Code != http.StatusUnprocessableEntity {
		t.Fatalf("family mismatch status = %d body=%s", mismatch.Code, mismatch.Body.String())
	}
}

func TestServerTableGameAdminRoutesRateLimitByActorAndIP(t *testing.T) {
	a := newTableGameTestAPI(t)
	a.seedTable("table-rate", "speed-baccarat")
	created := a.createRound("/v1/baccarat", "table-rate", "speed-baccarat", 1, time.Now().Add(time.Hour))
	previewPath := "/v1/admin/table-games/baccarat/rounds/" + fmt.Sprint(created["id"]) + "/preview?tenant_id=t1"
	newServer := func(actor string) *Server {
		cfg := testConfig()
		cfg.AdminToken = "admin-" + actor
		cfg.AdminActor = actor
		cfg.RateLimits.User = api.RateLimit{RatePerSecond: 0.001, Burst: 1}
		drawStore, err := draw.NewStore(a.env.gamePool, a.env.gameSchema)
		if err != nil {
			t.Fatal(err)
		}
		vault, err := draw.NewVault(drawStore, draw.VaultConfig{PasswordHash: "vault-password"})
		if err != nil {
			t.Fatal(err)
		}
		opts := a.env.opts
		opts.Config = cfg
		opts.TableGameRounds = tablegame.NewStore(a.env.gamePool, tablegame.WithGameCatalog(a.env.catalog), tablegame.WithBetPolicy(a.env.server.responsible))
		opts.TableGameDraws = drawStore
		opts.TableGameVault = vault
		srv, err := NewServer(opts)
		if err != nil {
			t.Fatal(err)
		}
		return srv
	}
	request := func(srv *Server, token, remoteAddr string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, previewPath, strings.NewReader(`{"reason":"rate audit","password":"wrong"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		req.RemoteAddr = remoteAddr
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	serverA := newServer("ops-a")
	if rec := request(serverA, "admin-ops-a", "203.0.113.1:1000"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("first admin attempt status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := request(serverA, "admin-ops-a", "203.0.113.1:2000"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("same actor+IP status = %d body=%s, want 429", rec.Code, rec.Body.String())
	}
	if rec := request(serverA, "admin-ops-a", "203.0.113.2:1000"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("same actor another IP status = %d body=%s, want actor bucket retained", rec.Code, rec.Body.String())
	}
	serverB := newServer("ops-b")
	if rec := request(serverB, "admin-ops-b", "203.0.113.1:1000"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("another actor same IP status = %d body=%s, want independent bucket", rec.Code, rec.Body.String())
	}
}

func TestTableGameAdminRoutesRequireAdminAndRejectForgedActor(t *testing.T) {
	a := newTableGameTestAPI(t)
	a.seedTable("table-admin-auth", "speed-baccarat")
	path := "/v1/admin/table-games/baccarat/tables/table-admin-auth/rounds?tenant_id=t1"
	body := map[string]any{"game_id": "speed-baccarat", "round_id": "admin-round", "round_no": 7,
		"opened_at": time.Now().Add(-time.Minute), "lock_at": time.Now().Add(time.Hour)}
	player := a.request(http.MethodPost, path, body, nil)
	if player.Code != http.StatusUnauthorized {
		t.Fatalf("player admin create status = %d body=%s, want 401", player.Code, player.Body.String())
	}
	created := a.adminRequest(http.MethodPost, path, body)
	if created.Code != http.StatusCreated {
		t.Fatalf("admin create status = %d body=%s", created.Code, created.Body.String())
	}
	data := decodeData(t, created)
	if data["id"] != "admin-round" || data["round_no"] != float64(7) {
		t.Fatalf("admin schedule not honored: %#v", data)
	}
	previewPath := "/v1/admin/table-games/baccarat/rounds/admin-round/preview?tenant_id=t1"
	forged := a.adminRequest(http.MethodPost, previewPath, map[string]any{
		"actor": "forged-admin", "reason": "audit", "password": "vault-password",
	})
	if forged.Code != http.StatusBadRequest {
		t.Fatalf("forged actor status = %d body=%s, want unknown actor field rejected", forged.Code, forged.Body.String())
	}
}

func TestTableGamePlayerCannotCreateOrPreviewRounds(t *testing.T) {
	a := newTableGameTestAPI(t)
	a.seedTable("table-admin-only", "speed-baccarat")
	created := a.request(http.MethodPost, "/v1/baccarat/tables/table-admin-only/rounds", map[string]any{
		"game_id": "speed-baccarat", "round_id": "player-controlled", "round_no": 99,
		"opened_at": time.Now().Add(-time.Hour), "lock_at": time.Now().Add(time.Hour),
	}, nil)
	if created.Code != http.StatusNotFound && created.Code != http.StatusForbidden {
		t.Fatalf("player create status = %d body=%s, want route removed or forbidden", created.Code, created.Body.String())
	}
	preview := a.request(http.MethodPost, "/v1/baccarat/rounds/player-controlled/preview", map[string]any{
		"actor": "forged-admin", "reason": "early peek", "password": "vault-password",
	}, nil)
	if preview.Code != http.StatusNotFound && preview.Code != http.StatusForbidden {
		t.Fatalf("player preview status = %d body=%s, want route removed or forbidden", preview.Code, preview.Body.String())
	}
	var rounds int
	if err := a.env.gamePool.QueryRow(a.env.ctx, `SELECT count(*) FROM table_rounds WHERE id='player-controlled'`).Scan(&rounds); err != nil {
		t.Fatal(err)
	}
	if rounds != 0 {
		t.Fatalf("player created %d rounds, want 0", rounds)
	}
}

func TestTableGameBetsRespectAcceptingSwitch(t *testing.T) {
	a := newTableGameTestAPI(t)
	a.seedTable("table-switch", "dragon-tiger")
	if _, err := a.env.gamePool.Exec(a.env.ctx, `
		INSERT INTO game_catalog (tenant_id, game_id, name, category, rule_version, asset_key, sort_order)
		VALUES ('t1', 'dragon-tiger', 'Dragon Tiger', 'table', '1.0.0', 'dragon-tiger', 1)
		ON CONFLICT (tenant_id, game_id) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	a.env.fundWallet(t, "t1", a.userID, "CNY", 100000)
	created := a.createRound("/v1/dragon-tiger", "table-switch", "dragon-tiger", 1, time.Now().Add(time.Hour))
	if _, err := a.env.catalog.SetAccepting(a.env.ctx, "t1", "dragon-tiger", false, "test-ops"); err != nil {
		t.Fatal(err)
	}
	bet := a.request(http.MethodPost, "/v1/dragon-tiger/rounds/"+fmt.Sprint(created["id"])+"/bets", map[string]any{
		"selection": "dragon", "stake_minor": 1000,
	}, map[string]string{"Idempotency-Key": "switch-bet"})
	if bet.Code != http.StatusConflict {
		t.Fatalf("bet while not accepting status = %d body=%s, want 409", bet.Code, bet.Body.String())
	}
	var bets int
	if err := a.env.gamePool.QueryRow(a.env.ctx, `SELECT count(*) FROM bet_idempotency WHERE idempotency_key='switch-bet'`).Scan(&bets); err != nil {
		t.Fatal(err)
	}
	if bets != 0 {
		t.Fatalf("accepted bets while switch off = %d, want 0", bets)
	}
}

func TestTableGameBetSerializesWithAcceptingSwitch(t *testing.T) {
	a := newTableGameTestAPI(t)
	a.seedTable("table-switch-race", "dragon-tiger")
	a.env.fundWallet(t, "t1", a.userID, "CNY", 100000)
	created := a.createRound("/v1/dragon-tiger", "table-switch-race", "dragon-tiger", 1, time.Now().Add(time.Hour))
	roundID := fmt.Sprint(created["id"])
	if _, err := a.env.gamePool.Exec(a.env.ctx, `
		CREATE FUNCTION pause_table_bet() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			PERFORM pg_sleep(0.75);
			RETURN NEW;
		END;
		$$;
		CREATE TRIGGER pause_table_bet BEFORE INSERT ON bets
		FOR EACH ROW EXECUTE FUNCTION pause_table_bet();`); err != nil {
		t.Fatalf("install bet pause trigger: %v", err)
	}

	betDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		betDone <- a.request(http.MethodPost, "/v1/dragon-tiger/rounds/"+roundID+"/bets", map[string]any{
			"selection": "dragon", "stake_minor": 1000,
		}, map[string]string{"Idempotency-Key": "switch-race-bet"})
	}()

	deadline := time.Now().Add(3 * time.Second)
	for {
		var sleeping int
		if err := a.env.gamePool.QueryRow(a.env.ctx, `
			SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND state = 'active'
			  AND wait_event = 'PgSleep' AND query LIKE '%INSERT INTO bets%'`).Scan(&sleeping); err != nil {
			t.Fatal(err)
		}
		if sleeping == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("bet did not reach insert trigger")
		}
		time.Sleep(5 * time.Millisecond)
	}

	switchDone := make(chan error, 1)
	go func() {
		_, err := a.env.catalog.SetAccepting(a.env.ctx, "t1", "dragon-tiger", false, "test-ops")
		switchDone <- err
	}()
	switchCompletedEarly := false
	select {
	case err := <-switchDone:
		switchCompletedEarly = true
		if err != nil {
			t.Fatalf("disable accepting: %v", err)
		}
	case <-time.After(100 * time.Millisecond):
	}

	bet := <-betDone
	if switchCompletedEarly {
		t.Fatalf("accepting switch completed while an accepted bet was still committing: status=%d body=%s", bet.Code, bet.Body.String())
	}
	if bet.Code != http.StatusCreated {
		t.Fatalf("serialized bet status = %d body=%s", bet.Code, bet.Body.String())
	}
	select {
	case err := <-switchDone:
		if err != nil {
			t.Fatalf("disable accepting after bet: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("accepting switch did not complete after bet committed")
	}

	walletID, err := a.env.ledger.CreateAccount(a.env.ctx, "t1", a.userID, "CNY")
	if err != nil {
		t.Fatal(err)
	}
	availableBefore, frozenBefore, _, _, err := a.env.ledger.GetBalance(a.env.ctx, walletID)
	if err != nil {
		t.Fatal(err)
	}
	late := a.request(http.MethodPost, "/v1/dragon-tiger/rounds/"+roundID+"/bets", map[string]any{
		"selection": "dragon", "stake_minor": 1000,
	}, map[string]string{"Idempotency-Key": "switch-race-late"})
	if late.Code != http.StatusConflict {
		t.Fatalf("bet after switch status = %d body=%s, want 409", late.Code, late.Body.String())
	}
	availableAfter, frozenAfter, _, _, err := a.env.ledger.GetBalance(a.env.ctx, walletID)
	if err != nil {
		t.Fatal(err)
	}
	if availableAfter != availableBefore || frozenAfter != frozenBefore {
		t.Fatalf("late bet changed balance from %d/%d to %d/%d", availableBefore, frozenBefore, availableAfter, frozenAfter)
	}
}

func TestCreateRoundCompensatesWhenOpeningFails(t *testing.T) {
	a := newTableGameTestAPI(t)
	a.seedTable("table-create-failure", "speed-baccarat")
	if _, err := a.env.gamePool.Exec(a.env.ctx, `
		CREATE FUNCTION reject_table_round_open() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.status = 'open' THEN
				RAISE EXCEPTION 'injected round open failure';
			END IF;
			RETURN NEW;
		END;
		$$;
		CREATE TRIGGER reject_table_round_open BEFORE UPDATE ON table_rounds
		FOR EACH ROW EXECUTE FUNCTION reject_table_round_open();`); err != nil {
		t.Fatalf("install round open failure trigger: %v", err)
	}

	rec := a.adminRequest(http.MethodPost, "/v1/admin/table-games/baccarat/tables/table-create-failure/rounds?tenant_id=t1", map[string]any{
		"game_id": "speed-baccarat", "round_id": "failed-open-round", "round_no": 1,
		"opened_at": time.Now().Add(-time.Minute), "lock_at": time.Now().Add(time.Hour),
	})
	if rec.Code < 400 || rec.Code >= 600 {
		t.Fatalf("create status = %d body=%s, want failure", rec.Code, rec.Body.String())
	}
	var roundStatus, drawStatus string
	if err := a.env.gamePool.QueryRow(a.env.ctx, `SELECT status FROM table_rounds WHERE id='failed-open-round'`).Scan(&roundStatus); err != nil {
		t.Fatal(err)
	}
	if err := a.env.gamePool.QueryRow(a.env.ctx, `SELECT status FROM draws WHERE id='failed-open-round'`).Scan(&drawStatus); err != nil {
		t.Fatal(err)
	}
	if roundStatus != "voided" || drawStatus != "voided" {
		t.Fatalf("failed creation left round/draw status = %q/%q, want voided/voided", roundStatus, drawStatus)
	}
	var bets int
	if err := a.env.gamePool.QueryRow(a.env.ctx, `SELECT count(*) FROM bets WHERE round_id='failed-open-round'`).Scan(&bets); err != nil {
		t.Fatal(err)
	}
	if bets != 0 {
		t.Fatalf("failed creation left %d bets, want 0", bets)
	}
}

func TestCreateRoundCompensatesWhenDrawCommitFails(t *testing.T) {
	a := newTableGameTestAPI(t)
	a.seedTable("table-commit-failure", "speed-baccarat")
	if _, err := a.env.gamePool.Exec(a.env.ctx, `
		CREATE FUNCTION reject_table_draw_commit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.status = 'betting_open' THEN
				RAISE EXCEPTION 'injected draw commit failure';
			END IF;
			RETURN NEW;
		END;
		$$;
		CREATE TRIGGER reject_table_draw_commit BEFORE UPDATE ON draws
		FOR EACH ROW EXECUTE FUNCTION reject_table_draw_commit();`); err != nil {
		t.Fatalf("install draw commit failure trigger: %v", err)
	}

	rec := a.adminRequest(http.MethodPost, "/v1/admin/table-games/baccarat/tables/table-commit-failure/rounds?tenant_id=t1", map[string]any{
		"game_id": "speed-baccarat", "round_id": "failed-commit-round", "round_no": 1,
		"opened_at": time.Now().Add(-time.Minute), "lock_at": time.Now().Add(time.Hour),
	})
	if rec.Code < 400 || rec.Code >= 600 {
		t.Fatalf("create status = %d body=%s, want failure", rec.Code, rec.Body.String())
	}
	var roundStatus, drawStatus string
	if err := a.env.gamePool.QueryRow(a.env.ctx, `SELECT status FROM table_rounds WHERE id='failed-commit-round'`).Scan(&roundStatus); err != nil {
		t.Fatal(err)
	}
	if err := a.env.gamePool.QueryRow(a.env.ctx, `SELECT status FROM draws WHERE id='failed-commit-round'`).Scan(&drawStatus); err != nil {
		t.Fatal(err)
	}
	if roundStatus != "voided" || drawStatus != "voided" {
		t.Fatalf("failed commit left round/draw status = %q/%q, want voided/voided", roundStatus, drawStatus)
	}
	var bets int
	if err := a.env.gamePool.QueryRow(a.env.ctx, `SELECT count(*) FROM bets WHERE round_id='failed-commit-round'`).Scan(&bets); err != nil {
		t.Fatal(err)
	}
	if bets != 0 {
		t.Fatalf("failed commit left %d bets, want 0", bets)
	}
}

func TestTableGamePlayerPreviewCannotChooseAuditActor(t *testing.T) {
	a := newTableGameTestAPI(t)
	a.seedTable("table-preview-actor", "speed-baccarat")
	created := a.createRound("/v1/baccarat", "table-preview-actor", "speed-baccarat", 1, time.Now().Add(time.Hour))
	preview := a.request(http.MethodPost, "/v1/baccarat/rounds/"+fmt.Sprint(created["id"])+"/preview", map[string]any{
		"actor": "forged-admin", "reason": "early peek", "password": "vault-password",
	}, nil)
	if preview.Code != http.StatusNotFound && preview.Code != http.StatusForbidden {
		t.Fatalf("player preview status = %d body=%s, want route removed or forbidden", preview.Code, preview.Body.String())
	}
	var forgedAudits int
	if err := a.env.gamePool.QueryRow(a.env.ctx, `SELECT count(*) FROM draw_vault_audits WHERE actor='forged-admin'`).Scan(&forgedAudits); err != nil {
		t.Fatal(err)
	}
	if forgedAudits != 0 {
		t.Fatalf("forged actor audit rows = %d, want 0", forgedAudits)
	}
}

func TestTableGameHandlersRequireIdentity(t *testing.T) {
	a := newTableGameTestAPI(t)
	req := httptest.NewRequest(http.MethodGet, "/v1/baccarat/tables/missing/rounds/current", nil)
	rec := httptest.NewRecorder()
	a.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing identity status = %d body=%s", rec.Code, rec.Body.String())
	}
}
