package gateway

import (
	"net/http"
	"testing"
)

func TestVisibleCatalogIncludesAllTenGamesAndRejectsHiddenDirectLink(t *testing.T) {
	cfg := testConfig()
	cfg.AdminToken = "admin-token"
	env := newTestEnv(t, cfg)
	rec := env.request(t, http.MethodGet, "/v1/games", nil, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("games status = %d body=%s", rec.Code, rec.Body.String())
	}
	games := decodeDataList(t, rec)
	if len(games) != 10 {
		t.Fatalf("visible games = %d, want 10: %s", len(games), rec.Body.String())
	}
	first := games[0].(map[string]any)
	if first["id"] != "speed-baccarat" || first["rule_version"] != "1.0.0" || first["asset_key"] != "speed-baccarat" {
		t.Fatalf("catalog mapping missing: %v", first)
	}
	for _, id := range []string{"dice.sicbo", "canada28", "mahjong"} {
		rec = env.request(t, http.MethodGet, "/v1/games/"+id, nil, "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("direct visible game %s = %d body=%s", id, rec.Code, rec.Body.String())
		}
	}

	rec = env.request(t, http.MethodPatch, "/v1/admin/games/dice.sicbo/display", map[string]any{
		"tenant_id": "t1", "enabled": false,
	}, "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated switch = %d", rec.Code)
	}
	rec = env.request(t, http.MethodPatch, "/v1/admin/games/dice.sicbo/display", map[string]any{
		"tenant_id": "t1", "enabled": false,
	}, "admin-token", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("hide game = %d body=%s", rec.Code, rec.Body.String())
	}
	if item := decodeData(t, rec); item["display_enabled"] != false || item["accepting_bets"] != false {
		t.Fatalf("hide did not disable betting: %v", item)
	}
	rec = env.request(t, http.MethodGet, "/v1/games/dice.sicbo", nil, "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("hidden direct link = %d, want 404", rec.Code)
	}
	rec = env.request(t, http.MethodGet, "/v1/games?search=%E9%AA%B0%E5%AE%9D", nil, "", nil)
	if rec.Code != http.StatusOK || len(decodeDataList(t, rec)) != 0 {
		t.Fatalf("hidden search result = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPlaceBetRejectsM7DedicatedGamesBeforeCreatingBets(t *testing.T) {
	env := newTestEnv(t, testConfig())
	token, userID := env.registerAndLogin(t, "dedicated_better", "Str0ng!Passw0rd")
	env.fundWallet(t, "t1", userID, "CNY", 1000000)

	for _, gameID := range []string{
		"canada28", "aviator", "lucky-racing", "fruit-machine", "mahjong",
		"baccarat", "speed-baccarat", "classic-baccarat", "lucky-baccarat",
		"dragon-tiger", "dice.sicbo", "sicbo", "dice",
	} {
		t.Run(gameID, func(t *testing.T) {
			tableID := "dedicated-table-" + gameID
			roundID := "dedicated-round-" + gameID
			if _, err := env.gamePool.Exec(env.ctx, `
				INSERT INTO game_catalog (tenant_id, game_id, name, category, rule_version, asset_key, sort_order)
				VALUES ('t1', $1, $1, 'test', '1.0.0', $1, 1000)
				ON CONFLICT (tenant_id, game_id) DO NOTHING`, gameID); err != nil {
				t.Fatal(err)
			}
			if _, err := env.gamePool.Exec(env.ctx, `
				INSERT INTO game_tables (id, tenant_id, game_id, currency, min_bet_minor, max_bet_minor, status)
				VALUES ($1, 't1', $2, 'CNY', 100, 100000000, 1)`, tableID, gameID); err != nil {
				t.Fatal(err)
			}
			if _, err := env.gamePool.Exec(env.ctx, `
				INSERT INTO rounds (id, tenant_id, table_id, kind, round_no, status, lock_at)
				VALUES ($1, 't1', $2, 1, 1, 2, now() + interval '1 hour')`, roundID, tableID); err != nil {
				t.Fatal(err)
			}

			key := "dedicated-" + gameID
			rec := env.request(t, http.MethodPost, "/v1/bets", map[string]any{
				"round_id": roundID, "game_id": gameID, "table_id": tableID,
				"bet_type": "main.big", "selection": "big", "amount_minor": 10000,
				"currency": "CNY", "odds": "1.95",
			}, token, map[string]string{"Idempotency-Key": key})
			if rec.Code != http.StatusConflict {
				t.Errorf("status = %d, want %d: %s", rec.Code, http.StatusConflict, rec.Body.String())
			}
			if code, _, _ := decodeError(t, rec); code != "GAME_REQUIRES_DEDICATED_API" {
				t.Errorf("error code = %q, want GAME_REQUIRES_DEDICATED_API", code)
			}
			var bets int
			if err := env.gamePool.QueryRow(env.ctx, `SELECT count(*) FROM bets WHERE round_id=$1 AND game_id=$2`, roundID, gameID).Scan(&bets); err != nil {
				t.Fatal(err)
			}
			if bets != 0 {
				t.Errorf("generic endpoint created %d bet(s)", bets)
			}
			var claims int
			if err := env.gamePool.QueryRow(env.ctx, `SELECT count(*) FROM bet_idempotency WHERE tenant_id='t1' AND idempotency_key=$1`, key).Scan(&claims); err != nil {
				t.Fatal(err)
			}
			if claims != 0 {
				t.Errorf("generic endpoint created %d idempotency claim(s)", claims)
			}
			if available, frozen := walletBuckets(t, env, token, "CNY"); available != 1000000 || frozen != 0 {
				t.Errorf("rejected bet moved money: available=%v frozen=%v", available, frozen)
			}
		})
	}
}

// The lobby status is the player's only hint that a game can be entered, so it has
// to be derived from the same switches the bet gate checks. A hardcoded ONLINE
// made a betting-closed game look playable, left the client's maintenance branch
// unreachable, and the player only learned the truth from a 409 on the first bet.
func TestLobbyReportsMaintenanceWhenBettingIsClosed(t *testing.T) {
	cfg := testConfig()
	cfg.AdminToken = "admin-token"
	env := newTestEnv(t, cfg)

	rec := env.request(t, http.MethodGet, "/v1/games", nil, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("games status = %d body=%s", rec.Code, rec.Body.String())
	}
	open := catalogGameByID(t, decodeDataList(t, rec), "dice.sicbo")
	if open["status"] != "ONLINE" || open["status_code"] != float64(1) {
		t.Fatalf("accepting game = %v/%v, want ONLINE/1", open["status"], open["status_code"])
	}

	rec = env.request(t, http.MethodPatch, "/v1/admin/games/dice.sicbo/accepting", map[string]any{
		"tenant_id": "t1", "accepting": false,
	}, "admin-token", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("close betting = %d body=%s", rec.Code, rec.Body.String())
	}

	// The game stays listed: only the display switch removes it from the lobby, and
	// a maintenance card is what tells the player why entering would fail.
	rec = env.request(t, http.MethodGet, "/v1/games", nil, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("games status = %d body=%s", rec.Code, rec.Body.String())
	}
	closed := catalogGameByID(t, decodeDataList(t, rec), "dice.sicbo")
	if closed["status"] != "MAINTENANCE" || closed["status_code"] != float64(2) {
		t.Fatalf("closed game = %v/%v, want MAINTENANCE/2", closed["status"], closed["status_code"])
	}
	if closed["display_enabled"] != true || closed["accepting_bets"] != false {
		t.Fatalf("closed game lost its switch state: %v", closed)
	}

	rec = env.request(t, http.MethodGet, "/v1/games/dice.sicbo", nil, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("player detail = %d body=%s", rec.Code, rec.Body.String())
	}
	if detail := decodeData(t, rec); detail["status"] != "MAINTENANCE" {
		t.Fatalf("player detail status = %v, want MAINTENANCE", detail["status"])
	}

	// The admin directory shares the view, and a hidden game is equally unplayable
	// even though the betting switch itself was never touched.
	rec = env.request(t, http.MethodPatch, "/v1/admin/games/canada28/display", map[string]any{
		"tenant_id": "t1", "enabled": false,
	}, "admin-token", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("hide game = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodGet, "/v1/admin/games?tenant_id=t1", nil, "admin-token", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin games = %d body=%s", rec.Code, rec.Body.String())
	}
	hidden := catalogGameByID(t, decodeDataList(t, rec), "canada28")
	if hidden["status"] != "MAINTENANCE" || hidden["accepting_bets"] != false {
		t.Fatalf("hidden admin row = %v, want MAINTENANCE with betting off", hidden)
	}
}

func catalogGameByID(t *testing.T, items []any, gameID string) map[string]any {
	t.Helper()
	for _, item := range items {
		game, _ := item.(map[string]any)
		if game["id"] == gameID {
			return game
		}
	}
	t.Fatalf("game %s not in directory: %d entries", gameID, len(items))
	return nil
}

func TestServerRejectsNewBetsWhenDisplayOrAcceptingIsOff(t *testing.T) {
	cfg := testConfig()
	cfg.AdminToken = "admin-token"
	env := newTestEnv(t, cfg)
	token, userID := env.registerAndLogin(t, "catalog_better", "Str0ng!Passw0rd")
	env.fundWallet(t, "t1", userID, "CNY", 100000)
	env.seedRound(t, "catalog-round", "catalog-table", 2)
	bet := map[string]any{
		"round_id": "catalog-round", "game_id": "game-1", "table_id": "catalog-table",
		"bet_type": "main.player", "selection": "player", "amount_minor": 10000,
		"currency": "CNY", "odds": "1.95",
	}
	rec := env.request(t, http.MethodPatch, "/v1/admin/games/game-1/accepting", map[string]any{
		"tenant_id": "t1", "accepting": false,
	}, "admin-token", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("close betting = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodPost, "/v1/bets", bet, token, map[string]string{"Idempotency-Key": "closed-bet"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("closed bet = %d body=%s", rec.Code, rec.Body.String())
	}
	if code, _, _ := decodeError(t, rec); code != "GAME_NOT_ACCEPTING" {
		t.Fatalf("closed bet code = %q", code)
	}
	if available, frozen := walletBuckets(t, env, token, "CNY"); available != 100000 || frozen != 0 {
		t.Fatalf("rejected bet moved money: available=%v frozen=%v", available, frozen)
	}

	rec = env.request(t, http.MethodPatch, "/v1/admin/games/game-1/display", map[string]any{
		"tenant_id": "t1", "enabled": false,
	}, "admin-token", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("hide game = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodPost, "/v1/bets", bet, token, map[string]string{"Idempotency-Key": "hidden-bet"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("hidden bet = %d body=%s", rec.Code, rec.Body.String())
	}
	if code, _, _ := decodeError(t, rec); code != "GAME_NOT_ACCEPTING" {
		t.Fatalf("hidden bet code = %q", code)
	}

	rec = env.request(t, http.MethodPatch, "/v1/admin/games/game-1/display", map[string]any{
		"tenant_id": "t2", "enabled": false,
	}, "admin-token", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant switch = %d body=%s", rec.Code, rec.Body.String())
	}
	var audits int
	if err := env.gamePool.QueryRow(env.ctx, `SELECT count(*) FROM game_catalog_audit WHERE game_id='game-1' AND actor='gateway-admin'`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 2 {
		t.Fatalf("catalog audits = %d, want 2", audits)
	}
}
