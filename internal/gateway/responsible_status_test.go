package gateway

import (
	"net/http"
	"testing"

	"bcgame/internal/responsible"
)

// TestRGStatusAndStats pins the player read surface: status defaults to the
// profile currency, carries the usage snapshot and the marketing flag, and
// stats reports the three calendar periods for the requested currency.
func TestRGStatusAndStats(t *testing.T) {
	env := newTestEnvWithResponsible(t, responsible.Config{
		HelpResources: map[string][]responsible.HelpResource{
			"CN": {{Label: "Helpline", Phone: "12345"}},
		},
	})
	token, _ := env.registerAndLogin(t, "rgstatususer", "password-123")

	resp := env.request(t, http.MethodGet, "/v1/rg/status?currency=CNY", nil, token, nil)
	if resp.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
	}
	body := decodeData(t, resp)
	if body["currency"] != "CNY" {
		t.Fatalf("currency=%v", body["currency"])
	}
	if _, ok := body["usage"]; !ok {
		t.Fatalf("missing usage: %v", body)
	}
	if body["marketing_blocked"] != false {
		t.Fatalf("marketing_blocked=%v", body["marketing_blocked"])
	}
	for _, key := range []string{"restrictions", "limits", "pending", "reminders", "help"} {
		if _, ok := body[key]; !ok {
			t.Fatalf("missing %s: %v", key, body)
		}
	}

	// Without ?currency= the profile currency (the registration default) is
	// used, so the endpoint works for a client that sends no parameter.
	resp = env.request(t, http.MethodGet, "/v1/rg/status", nil, token, nil)
	if resp.Code != http.StatusOK {
		t.Fatalf("default currency status=%d body=%s", resp.Code, resp.Body.String())
	}
	if got := decodeData(t, resp)["currency"]; got != testConfig().DefaultCurrency {
		t.Fatalf("default currency=%v", got)
	}

	// An explicit currency that differs from the profile currency wins.
	resp = env.request(t, http.MethodGet, "/v1/rg/status?currency=USD", nil, token, nil)
	if resp.Code != http.StatusOK {
		t.Fatalf("explicit currency status=%d body=%s", resp.Code, resp.Body.String())
	}
	if got := decodeData(t, resp)["currency"]; got != "USD" {
		t.Fatalf("explicit currency=%v", got)
	}

	resp = env.request(t, http.MethodGet, "/v1/rg/stats?currency=CNY", nil, token, nil)
	if resp.Code != http.StatusOK {
		t.Fatalf("stats=%d body=%s", resp.Code, resp.Body.String())
	}
	stats := decodeData(t, resp)
	for _, period := range []string{"day", "week", "month"} {
		entry, ok := stats[period].(map[string]any)
		if !ok {
			t.Fatalf("missing %s stats: %v", period, stats)
		}
		for _, field := range []string{"deposits", "wagers", "net_minor", "loss_minor"} {
			if _, ok := entry[field]; !ok {
				t.Fatalf("%s missing %s: %v", period, field, entry)
			}
		}
	}
}

// TestRGStatusWithoutResponsibleIsNotFound proves the routes are not mounted
// when the gateway runs without a responsible service.
func TestRGStatusWithoutResponsibleIsNotFound(t *testing.T) {
	env := newTestEnv(t, testConfig())
	token, _ := env.registerAndLogin(t, "rgoffuser", "password-123")
	env.server.responsible = nil

	resp := env.request(t, http.MethodGet, "/v1/rg/status", nil, token, nil)
	if resp.Code != http.StatusNotFound {
		t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
	}
}

// TestRGStatusLimitRemaining pins the player JSON contract for the per-limit
// remaining quota (spec §4/§7.1): a configured limit carries remaining =
// value - used, here the full value because the fresh player has no usage.
func TestRGStatusLimitRemaining(t *testing.T) {
	env := newTestEnvWithResponsible(t, responsible.Config{})
	token, _ := env.registerAndLogin(t, "rgremaininguser", "password-123")

	resp := env.requestRaw(t, http.MethodPost, "/v1/rg/limits",
		`{"currency":"CNY","kind":1,"period":1,"value":100000}`, token, nil)
	if resp.Code != http.StatusCreated {
		t.Fatalf("limit status=%d body=%s", resp.Code, resp.Body.String())
	}

	resp = env.request(t, http.MethodGet, "/v1/rg/status?currency=CNY", nil, token, nil)
	if resp.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
	}
	limits, ok := decodeData(t, resp)["limits"].([]any)
	if !ok || len(limits) != 1 {
		t.Fatalf("limits=%v, want one configured limit", decodeData(t, resp)["limits"])
	}
	limit, ok := limits[0].(map[string]any)
	if !ok {
		t.Fatalf("limit=%v, want an object", limits[0])
	}
	if _, ok := limit["remaining"]; !ok {
		t.Fatalf("limit missing remaining key: %v", limit)
	}
	if remaining, _ := limit["remaining"].(float64); remaining != 100000 {
		t.Fatalf("remaining=%v, want 100000 (no usage yet)", limit["remaining"])
	}
}
