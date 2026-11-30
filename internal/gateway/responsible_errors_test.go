package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"bcgame/internal/responsible"
)

// TestResponsibleViolationMapping pins the responsible-gambling envelope: the
// violation supplies the status, the stable code and the neutral message, and
// no generic classifier may override them. Every custom writer reachable from a
// gated bet/deposit path is covered, because a fall-through would surface a
// limit rejection as 400 validation or 500 internal.
func TestResponsibleViolationMapping(t *testing.T) {
	env := newTestEnv(t, testConfig())
	violation := &responsible.Violation{
		Code:       "RG_SELF_EXCLUDED",
		HTTPStatus: http.StatusForbidden,
		Detail:     "self-excluded",
	}
	limitViolation := &responsible.Violation{
		Code:       "RG_LIMIT_EXCEEDED",
		HTTPStatus: http.StatusUnprocessableEntity,
		Detail:     "deposit limit exceeded",
	}

	assertViolation := func(t *testing.T, rec *httptest.ResponseRecorder, status int, code, detail string) {
		t.Helper()
		if rec.Code != status {
			t.Fatalf("status = %d, want %d; body=%s", rec.Code, status, rec.Body.String())
		}
		gotCode, gotMessage, _ := decodeError(t, rec)
		if gotCode != code {
			t.Fatalf("code = %q, want %q; body=%s", gotCode, code, rec.Body.String())
		}
		if !strings.Contains(gotMessage, detail) {
			t.Fatalf("message = %q, want it to contain %q", gotMessage, detail)
		}
	}

	t.Run("respondError", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/deposits", nil)
		rec := httptest.NewRecorder()
		env.server.respondError(rec, req, "test", violation)
		assertViolation(t, rec, http.StatusForbidden, "RG_SELF_EXCLUDED", "self-excluded")
	})

	t.Run("writeGameError", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/bets", nil)
		rec := httptest.NewRecorder()
		writeGameError(rec, req, violation)
		assertViolation(t, rec, http.StatusForbidden, "RG_SELF_EXCLUDED", "self-excluded")
	})

	t.Run("writeTableGameError", func(t *testing.T) {
		// Before the mapping this dropped into the "internal error" fallback.
		req := httptest.NewRequest(http.MethodPost, "/v1/baccarat/rounds/r1/bets", nil)
		rec := httptest.NewRecorder()
		writeTableGameError(rec, req, violation)
		assertViolation(t, rec, http.StatusForbidden, "RG_SELF_EXCLUDED", "self-excluded")
	})

	t.Run("writeCanada28Error", func(t *testing.T) {
		// Before the mapping this dropped into the 400 VALIDATION_FAILED fallback.
		req := httptest.NewRequest(http.MethodPost, "/v1/games/canada28/bets", nil)
		rec := httptest.NewRecorder()
		writeCanada28Error(rec, req, limitViolation)
		assertViolation(t, rec, http.StatusUnprocessableEntity, "RG_LIMIT_EXCEEDED", "deposit limit exceeded")
	})

	t.Run("slotWriteError", func(t *testing.T) {
		routes := &slotRoutes{server: env.server}
		req := httptest.NewRequest(http.MethodPost, "/v1/slots/spin", nil)
		rec := httptest.NewRecorder()
		routes.writeError(rec, req, violation)
		assertViolation(t, rec, http.StatusForbidden, "RG_SELF_EXCLUDED", "self-excluded")
	})

	t.Run("sicBoWriteError", func(t *testing.T) {
		handler := &sicBoHandler{server: env.server}
		req := httptest.NewRequest(http.MethodPost, "/v1/sicbo/bets", nil)
		rec := httptest.NewRecorder()
		handler.writeError(rec, req, violation)
		assertViolation(t, rec, http.StatusForbidden, "RG_SELF_EXCLUDED", "self-excluded")
	})
}

// TestResponsibleConfigReachesGatedStores proves newTestEnvWithResponsible
// rebinds the gated stores instead of leaving them on the default-config
// service. The custom 30m session window keeps a heartbeat active across a 10m
// idle gap, so only a store bound to that config can see the 600s of online
// time and enforce the 300s session limit. With the default (zero) window the
// same bet would pass the gate.
func TestResponsibleConfigReachesGatedStores(t *testing.T) {
	env := newTestEnvWithResponsible(t, responsible.Config{
		SessionActiveWindow: 30 * time.Minute,
		HeartbeatMaxGap:     30 * time.Minute,
		LossReminderMinor:   map[string]int64{},
		HelpResources:       map[string][]responsible.HelpResource{},
	})
	token, userID := env.registerAndLogin(t, "rg_config_player", "Str0ng!Passw0rd")
	env.fundWallet(t, "t1", userID, "CNY", 100000)
	env.seedRound(t, "round-rg-1", "table-rg-1", 2)

	// A fresh limit applies immediately; only an increase is deferred. Duration
	// limits accept 300s..86400s, so 300 is the smallest enforcing value.
	threshold := int64(300)
	if _, pending, err := env.server.responsible.SetLimit(env.ctx, "t1", userID, "CNY",
		responsible.KindSessionDuration, responsible.PeriodSession, &threshold, "player"); err != nil || pending {
		t.Fatalf("set session limit: pending=%v err=%v", pending, err)
	}
	if _, err := env.server.responsible.RecordActivity(env.ctx, "t1", userID, "sess-rg"); err != nil {
		t.Fatalf("first heartbeat: %v", err)
	}
	env.rgClock.now = env.rgClock.now.Add(10 * time.Minute)
	if _, err := env.server.responsible.RecordActivity(env.ctx, "t1", userID, "sess-rg"); err != nil {
		t.Fatalf("second heartbeat: %v", err)
	}
	env.rgClock.now = env.rgClock.now.Add(10 * time.Minute)

	rec := env.request(t, http.MethodPost, "/v1/bets", map[string]any{
		"round_id": "round-rg-1", "game_id": "game-1", "table_id": "table-rg-1",
		"bet_type": "main.player", "selection": "player",
		"amount_minor": 10000, "currency": "CNY", "odds": "1.95",
	}, token, map[string]string{"Idempotency-Key": "rg-config-bet"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bet status = %d, want 403; body=%s", rec.Code, rec.Body.String())
	}
	if code, _, _ := decodeError(t, rec); code != "RG_SESSION_LIMIT" {
		t.Fatalf("bet code = %q, want RG_SESSION_LIMIT; body=%s", code, rec.Body.String())
	}

	// The deposit store is rebound too, so a restriction blocks the order.
	if _, err := env.server.responsible.StartSelfExclusion(env.ctx, "t1", userID, 0, "player"); err != nil {
		t.Fatalf("start self-exclusion: %v", err)
	}
	rec = env.request(t, http.MethodPost, "/v1/deposits", map[string]any{
		"channel_id": "bank_cn_01", "currency": "CNY", "amount_minor": 5000,
	}, token, map[string]string{"Idempotency-Key": "rg-config-deposit"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("deposit status = %d, want 403; body=%s", rec.Code, rec.Body.String())
	}
	if code, _, _ := decodeError(t, rec); code != "RG_SELF_EXCLUDED" {
		t.Fatalf("deposit code = %q, want RG_SELF_EXCLUDED; body=%s", code, rec.Body.String())
	}
}
