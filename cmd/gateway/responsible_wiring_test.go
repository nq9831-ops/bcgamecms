package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"bcgame/internal/responsible"
)

// TestGatewayResponsibleWiring drives the composed production gateway end to
// end: a player self-exclusion must succeed through the mounted RG routes, and
// the deposit, bet and promotion-claim gates must all honour the restriction.
// Without the cmd/gateway wiring the RG routes stay unmounted (404) and the
// stores accept the deposit, bet and claim.
func TestGatewayResponsibleWiring(t *testing.T) {
	env := newWiringStack(t)
	token, userID := wiringRegisterAndLogin(t, env, "rg_wiring_user")
	// Before any restriction the deposit must succeed, so the 403 below is
	// attributable to the self-exclusion rather than broken deposit wiring.
	rec := wiringRequest(env, http.MethodPost, "/v1/deposits",
		`{"channel_id":"bank_cn_01","currency":"CNY","amount_minor":1000}`, token, "rg-wiring-deposit-before")
	if rec.Code != http.StatusCreated {
		t.Fatalf("pre-exclusion deposit=%d body=%s", rec.Code, rec.Body.String())
	}
	// The player API only accepts 6m, 1y or permanent for self-exclusion.
	rec = wiringRequest(env, http.MethodPost, "/v1/rg/self-exclusion", `{"duration":"6m","confirm":true}`, token, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("exclude=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = wiringRequest(env, http.MethodPost, "/v1/deposits",
		`{"channel_id":"bank_cn_01","currency":"CNY","amount_minor":1000}`, token, "rg-wiring-deposit")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("deposit=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "RG_SELF_EXCLUDED") {
		t.Fatalf("deposit body=%s, want RG_SELF_EXCLUDED", rec.Body.String())
	}
	_, err := env.game.PlaceBet(context.Background(), env.ledger, "t1", userID, "round-1", "game-1", "table-1", "CNY",
		1000, "2.00", "main.player", "player", "rg-wiring-bet")
	var violation *responsible.Violation
	if !errors.As(err, &violation) || violation.Code != "RG_SELF_EXCLUDED" || violation.HTTPStatus != http.StatusForbidden {
		t.Fatalf("bet gate err=%v, want RG_SELF_EXCLUDED with status 403", err)
	}
	rec = wiringRequest(env, http.MethodPost, "/v1/promotions/wiring-reload/claim", "", token, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("claim=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "RG_SELF_EXCLUDED") {
		t.Fatalf("claim body=%s, want RG_SELF_EXCLUDED", rec.Body.String())
	}
}

// TestResponsibleConfigFromEnv proves the gateway reuses the responsible
// ConfigFromEnv validation and adds the production guard: a production start
// without help resources must fail, mirroring the compliance production check.
func TestResponsibleConfigFromEnv(t *testing.T) {
	cfg, err := responsibleConfigFromEnv(emptyEnv)
	if err != nil {
		t.Fatalf("default responsible config: %v", err)
	}
	if cfg.LimitIncreaseDelay != 24*time.Hour || cfg.SessionActiveWindow != 5*time.Minute ||
		cfg.HeartbeatMaxGap != 2*time.Minute || len(cfg.HelpResources) != 0 {
		t.Fatalf("unexpected responsible defaults: %+v", cfg)
	}
	env := map[string]string{"APP_ENV": "production"}
	if _, err := responsibleConfigFromEnv(func(key string) string { return env[key] }); err == nil {
		t.Fatal("production without RG_HELP_RESOURCES must fail")
	}
	env["RG_HELP_RESOURCES"] = `{"default":[{"label":"Help","url":"https://example.org/help"}]}`
	if _, err := responsibleConfigFromEnv(func(key string) string { return env[key] }); err != nil {
		t.Fatalf("configured production responsible: %v", err)
	}
	env["RG_HELP_RESOURCES"] = `{"default":[{"label":"Help","url":"http://example.org/help"}]}`
	if _, err := responsibleConfigFromEnv(func(key string) string { return env[key] }); err == nil {
		t.Fatal("non-https help resource must fail")
	}
}
