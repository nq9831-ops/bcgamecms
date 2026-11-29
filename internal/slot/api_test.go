package slot

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type testIdentity struct {
	admin  bool
	userID string
}

func (testIdentity) TenantID(*http.Request) (string, error) { return "t1", nil }
func (i testIdentity) UserID(*http.Request) (string, error) {
	if i.userID != "" {
		return i.userID, nil
	}
	return "u1", nil
}
func (i testIdentity) CanConfigure(*http.Request) bool { return i.admin }

func TestHTTPAPIRejectsForcedOutcomeAndProtectsAdminRoutes(t *testing.T) {
	env := setupSlot(t, rand.Reader)
	env.saveDefault(t, FruitMachineGameID)
	env.seedSpin(t, FruitMachineGameID)
	handler := NewHandler(env.service, testIdentity{})

	forced := bytes.NewBufferString(`{"round_id":"round-slot","game_id":"fruit-machine","table_id":"table-slot","currency":"CNY","stake":10000,"idempotency_key":"forced","forced_result":"jackpot"}`)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/slots/spins", forced))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("forced outcome status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if n := slotCount(t, env, `SELECT count(*) FROM bets`); n != 0 {
		t.Fatalf("forced outcome created %d bets", n)
	}

	body := bytes.NewBufferString(`{"round_id":"round-slot","game_id":"fruit-machine","table_id":"table-slot","currency":"CNY","stake":10000,"idempotency_key":"http-spin"}`)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/slots/spins", body))
	if rec.Code != http.StatusOK {
		t.Fatalf("spin status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var spin Spin
	if err := json.Unmarshal(rec.Body.Bytes(), &spin); err != nil {
		t.Fatal(err)
	}
	if spin.ResultHash == "" {
		t.Fatal("HTTP spin did not return sealed result")
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/slots/configs/fruit-machine", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("active config status = %d", rec.Code)
	}

	cfg, _ := DefaultConfig(FruitMachineGameID)
	cfg.PrizePoolMinor++
	raw, _ := json.Marshal(cfg)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/v1/slots/configs/fruit-machine", bytes.NewReader(raw)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin config write status = %d, want 403", rec.Code)
	}

	adminHandler := NewHandler(env.service, testIdentity{admin: true})
	rec = httptest.NewRecorder()
	adminHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/v1/slots/configs/fruit-machine", bytes.NewReader(raw)))
	if rec.Code != http.StatusOK {
		t.Fatalf("admin config write status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var saved VersionedConfig
	if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Version != 2 {
		t.Fatalf("saved version = %d, want 2", saved.Version)
	}

	for _, path := range []string{"/v1/slots/math/fruit-machine", "/v1/slots/stats/fruit-machine"} {
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("non-admin %s status = %d, want 403", path, rec.Code)
		}
		rec = httptest.NewRecorder()
		adminHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("admin %s status = %d, body = %s", path, rec.Code, rec.Body.String())
		}
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/slots/spins/"+spin.ID, nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), spin.ResultHash) {
		t.Fatalf("player spin read status = %d, body = %s", rec.Code, rec.Body.String())
	}

	backendHandler := NewHandler(env.service, testIdentity{admin: true, userID: "ops-user"})
	rec = httptest.NewRecorder()
	backendHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/slots/spins/"+spin.ID, nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("ordinary backend spin preview status = %d, want 404", rec.Code)
	}
}
