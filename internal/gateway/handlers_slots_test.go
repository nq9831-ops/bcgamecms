package gateway

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"bcgame/internal/api"
	"bcgame/internal/slot"
)

func newSlotGatewayEnv(t *testing.T) *testEnv {
	t.Helper()
	cfg := testConfig()
	cfg.AdminToken = "slot-admin-token"
	env := newTestEnv(t, cfg)
	applyMigrations(t, env.ctx, env.gamePool, "../../db/game/migrations/009_slots.sql")
	slots := slot.NewService(env.gamePool, env.game, env.ledger)
	t.Cleanup(slots.Close)

	base := env.server.handler
	mux := http.NewServeMux()
	mux.Handle("/", base)
	if err := RegisterSlotRoutes(mux, env.server, slots); err != nil {
		t.Fatalf("register slot routes: %v", err)
	}
	env.server.handler = api.RequestID(env.server.security(api.Logging(env.server.logger, api.Recover(env.server.logger, mux))))
	return env
}

func TestSlotUnknownErrorReturnsInternalServerError(t *testing.T) {
	h := &slotRoutes{server: &Server{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/slots/configs/fruit-machine", nil)
	h.writeError(rec, req, errors.New("database unavailable"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("unknown slot error = %d, want 500; body=%s", rec.Code, rec.Body.String())
	}
}

func TestSlotRoutesInitializeDefaultsAndProtectAdminAPIs(t *testing.T) {
	env := newSlotGatewayEnv(t)

	for _, gameID := range []string{slot.FruitMachineGameID, slot.MahjongGameID} {
		rec := env.request(t, http.MethodGet, "/v1/slots/configs/"+gameID, nil, "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("get %s config = %d body=%s", gameID, rec.Code, rec.Body.String())
		}
		cfg := decodeData(t, rec)
		if cfg["game_id"] != gameID || cfg["enabled"] != true {
			t.Fatalf("unexpected default config: %v", cfg)
		}
		if strings.Contains(rec.Body.String(), "forced_result") {
			t.Fatalf("config exposes intervention fields: %s", rec.Body.String())
		}
	}
	var configs int
	if err := env.gamePool.QueryRow(env.ctx, `SELECT count(*) FROM slot_configs WHERE tenant_id='t1'`).Scan(&configs); err != nil {
		t.Fatal(err)
	}
	if configs != 2 {
		t.Fatalf("default config count = %d, want 2", configs)
	}

	fruit, err := slot.DefaultConfig(slot.FruitMachineGameID)
	if err != nil {
		t.Fatal(err)
	}
	fruit.PrizePoolMinor++
	rec := env.request(t, http.MethodPut, "/v1/slots/configs/fruit-machine", fruit, "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated config write = %d body=%s", rec.Code, rec.Body.String())
	}
	player, _ := env.registerAndLogin(t, "slotadminplayer", "Str0ng!Passw0rd")
	rec = env.request(t, http.MethodPut, "/v1/slots/configs/fruit-machine", fruit, player, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("player config write = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodPut, "/v1/slots/configs/fruit-machine", fruit, "slot-admin-token", nil)
	if rec.Code != http.StatusOK || decodeData(t, rec)["version"] != float64(2) {
		t.Fatalf("admin config write = %d body=%s", rec.Code, rec.Body.String())
	}

	for _, path := range []string{"/v1/slots/math/fruit-machine", "/v1/slots/stats/fruit-machine"} {
		rec = env.request(t, http.MethodGet, path, nil, "", nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s = %d body=%s", path, rec.Code, rec.Body.String())
		}
		rec = env.request(t, http.MethodGet, path, nil, "slot-admin-token", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("admin %s = %d body=%s", path, rec.Code, rec.Body.String())
		}
	}

	raw, err := json.Marshal(fruit)
	if err != nil {
		t.Fatal(err)
	}
	var intervention map[string]any
	if err := json.Unmarshal(raw, &intervention); err != nil {
		t.Fatal(err)
	}
	intervention["forced_result"] = "jackpot"
	rec = env.request(t, http.MethodPut, "/v1/slots/configs/fruit-machine", intervention, "slot-admin-token", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("forced config field = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestSlotRoutesSpinLifecycleAndNoBackendPreview(t *testing.T) {
	env := newSlotGatewayEnv(t)
	token, userID := env.registerAndLogin(t, "slotplayer", "Str0ng!Passw0rd")
	env.fundWallet(t, "t1", userID, "CNY", 1_000_000)
	if _, err := env.gamePool.Exec(env.ctx, `
		INSERT INTO game_tables (id, tenant_id, game_id, currency, min_bet_minor, max_bet_minor, status, odds_config)
		VALUES ('slot-table', 't1', 'fruit-machine', 'CNY', 1, 1000000000, 1, '{}'::jsonb);
		INSERT INTO rounds (id, tenant_id, table_id, kind, round_no, status, lock_at)
		VALUES ('slot-round', 't1', 'slot-table', 1, 1, 2, now() + interval '1 hour')`); err != nil {
		t.Fatal(err)
	}

	body := map[string]any{
		"round_id": "slot-round", "game_id": "fruit-machine", "table_id": "slot-table",
		"currency": "CNY", "stake": 10000, "idempotency_key": "gateway-slot-spin",
	}
	rec := env.request(t, http.MethodPost, "/v1/slots/spins", body, "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated spin = %d body=%s", rec.Code, rec.Body.String())
	}
	body["forced_result"] = "jackpot"
	rec = env.request(t, http.MethodPost, "/v1/slots/spins", body, token, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("forced spin = %d body=%s", rec.Code, rec.Body.String())
	}
	var bets int
	if err := env.gamePool.QueryRow(env.ctx, `SELECT count(*) FROM bets`).Scan(&bets); err != nil {
		t.Fatal(err)
	}
	if bets != 0 {
		t.Fatalf("forced spin created %d bets", bets)
	}

	delete(body, "forced_result")
	rec = env.request(t, http.MethodPost, "/v1/slots/spins", body, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("spin = %d body=%s", rec.Code, rec.Body.String())
	}
	spin := decodeData(t, rec)
	spinID, _ := spin["id"].(string)
	if spinID == "" || spin["result_hash"] == "" || spin["status"] != float64(3) {
		t.Fatalf("unexpected settled spin: %v", spin)
	}

	rec = env.request(t, http.MethodGet, "/v1/slots/spins/"+spinID, nil, token, nil)
	if rec.Code != http.StatusOK || decodeData(t, rec)["result_hash"] != spin["result_hash"] {
		t.Fatalf("player spin read = %d body=%s", rec.Code, rec.Body.String())
	}
	other, _ := env.registerAndLogin(t, "slotother", "Str0ng!Passw0rd")
	rec = env.request(t, http.MethodGet, "/v1/slots/spins/"+spinID, nil, other, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("foreign spin read = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodGet, "/v1/slots/spins/"+spinID, nil, "slot-admin-token", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("backend spin preview = %d body=%s", rec.Code, rec.Body.String())
	}
	for _, path := range []string{"/v1/slots/preview", "/v1/slots/spins/" + spinID + "/preview"} {
		rec = env.request(t, http.MethodGet, path, nil, "slot-admin-token", nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("preview route %s = %d body=%s", path, rec.Code, rec.Body.String())
		}
	}

	rec = env.request(t, http.MethodGet, "/v1/slots/stats/fruit-machine", nil, "slot-admin-token", nil)
	if rec.Code != http.StatusOK || decodeData(t, rec)["spins"] != float64(1) {
		t.Fatalf("slot stats = %d body=%s", rec.Code, rec.Body.String())
	}
}
