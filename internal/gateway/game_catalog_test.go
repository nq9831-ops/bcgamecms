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

func TestServerRejectsNewBetsWhenDisplayOrAcceptingIsOff(t *testing.T) {
	cfg := testConfig()
	cfg.AdminToken = "admin-token"
	env := newTestEnv(t, cfg)
	token, userID := env.registerAndLogin(t, "catalog_better", "Str0ng!Passw0rd")
	env.fundWallet(t, "t1", userID, "CNY", 100000)
	if _, err := env.gamePool.Exec(env.ctx, `
		INSERT INTO game_tables (id, tenant_id, game_id, currency, min_bet_minor, max_bet_minor, status)
		VALUES ('catalog-table', 't1', 'speed-baccarat', 'CNY', 100, 100000000, 1);
		INSERT INTO rounds (id, tenant_id, table_id, kind, round_no, status, lock_at)
		VALUES ('catalog-round', 't1', 'catalog-table', 1, 1, 2, now() + interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	bet := map[string]any{
		"round_id": "catalog-round", "game_id": "speed-baccarat", "table_id": "catalog-table",
		"bet_type": "main.player", "selection": "player", "amount_minor": 10000,
		"currency": "CNY", "odds": "1.95",
	}
	rec := env.request(t, http.MethodPatch, "/v1/admin/games/speed-baccarat/accepting", map[string]any{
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

	rec = env.request(t, http.MethodPatch, "/v1/admin/games/speed-baccarat/display", map[string]any{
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

	rec = env.request(t, http.MethodPatch, "/v1/admin/games/speed-baccarat/display", map[string]any{
		"tenant_id": "t2", "enabled": false,
	}, "admin-token", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant switch = %d body=%s", rec.Code, rec.Body.String())
	}
	var audits int
	if err := env.gamePool.QueryRow(env.ctx, `SELECT count(*) FROM game_catalog_audit WHERE game_id='speed-baccarat' AND actor='gateway-admin'`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 2 {
		t.Fatalf("catalog audits = %d, want 2", audits)
	}
}
