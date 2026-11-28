package gateway

import (
	"net/http"
	"testing"

	"bcgame/internal/api"
)

func TestRateLimitRejectsNthPlusOne(t *testing.T) {
	cfg := testConfig()
	cfg.RateLimits.User = api.RateLimit{RatePerSecond: 0.001, Burst: 2}
	env := newTestEnv(t, cfg)
	token, _ := env.registerAndLogin(t, "heidi", "Str0ng!Passw0rd")

	for i := 1; i <= 2; i++ {
		if rec := env.request(t, http.MethodGet, "/v1/me", nil, token, nil); rec.Code != http.StatusOK {
			t.Fatalf("request %d status = %d body=%s", i, rec.Code, rec.Body.String())
		}
	}
	rec := env.request(t, http.MethodGet, "/v1/me", nil, token, nil)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("request 3 status = %d, want 429", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatal("429 must carry Retry-After")
	}
	code, _, requestID := decodeError(t, rec)
	if code != "RATE_LIMITED" || requestID == "" {
		t.Fatalf("unexpected 429 envelope: %q/%q", code, requestID)
	}
}

func TestDefaultConfigIsValid(t *testing.T) {
	cfg := DefaultConfig()
	if err := cfg.RateLimits.Validate(); err != nil {
		t.Fatalf("default rate limits invalid: %v", err)
	}
	if cfg.DefaultTenant == "" || cfg.DefaultCurrency == "" {
		t.Fatalf("defaults missing: %+v", cfg)
	}
}

func TestRateLimitsFromEnv(t *testing.T) {
	base := DefaultConfig().RateLimits

	got, err := RateLimitsFromEnv(func(string) string { return "" })
	if err != nil {
		t.Fatalf("empty env: %v", err)
	}
	if got != base {
		t.Fatalf("empty env = %+v, want defaults %+v", got, base)
	}

	env := map[string]string{
		"GATEWAY_RATE_USER_PER_SECOND": "5",
		"GATEWAY_RATE_USER_BURST":      "10",
		"GATEWAY_RATE_IP_PER_SECOND":   "50",
	}
	got, err = RateLimitsFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("override env: %v", err)
	}
	if got.User != (api.RateLimit{RatePerSecond: 5, Burst: 10}) {
		t.Fatalf("user limits = %+v", got.User)
	}
	if got.IP.RatePerSecond != 50 || got.IP.Burst != base.IP.Burst {
		t.Fatalf("ip limits = %+v", got.IP)
	}

	if _, err := RateLimitsFromEnv(func(k string) string {
		if k == "GATEWAY_RATE_IP_BURST" {
			return "0"
		}
		return ""
	}); err == nil {
		t.Fatal("zero burst must be rejected")
	}
	if _, err := RateLimitsFromEnv(func(k string) string {
		if k == "GATEWAY_RATE_TENANT_PER_SECOND" {
			return "fast"
		}
		return ""
	}); err == nil {
		t.Fatal("non-numeric rate must be rejected")
	}
}
