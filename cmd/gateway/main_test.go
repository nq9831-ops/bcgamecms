package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bcgame/internal/gateway"
)

func emptyEnv(string) string { return "" }

func TestGatewayConfigFromEnvDefaults(t *testing.T) {
	cfg, err := gatewayConfigFromEnv(emptyEnv)
	if err != nil {
		t.Fatalf("gatewayConfigFromEnv: %v", err)
	}
	defaults := gateway.DefaultConfig()
	if cfg.DefaultTenant != defaults.DefaultTenant || cfg.DefaultCurrency != defaults.DefaultCurrency {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if cfg.RateLimits != defaults.RateLimits {
		t.Fatalf("rate limits = %+v, want %+v", cfg.RateLimits, defaults.RateLimits)
	}
	if cfg.WithdrawStepUpThresholdMinor != 0 {
		t.Fatalf("withdraw step-up threshold = %d, want 0", cfg.WithdrawStepUpThresholdMinor)
	}
}

func TestGatewayConfigFromEnvOverrides(t *testing.T) {
	env := map[string]string{
		"GATEWAY_DEFAULT_TENANT":           "t9",
		"GATEWAY_DEFAULT_CURRENCY":         "USD",
		"GATEWAY_RATE_USER_PER_SECOND":     "5",
		"GATEWAY_RATE_USER_BURST":          "7",
		"GATEWAY_AUTH_RATE_PER_SECOND":     "2",
		"GATEWAY_AUTH_RATE_BURST":          "3",
		"ADMIN_TOKEN":                      "admin-secret",
		"ADMIN_ACTOR":                      "gateway-ops",
		"WITHDRAW_STEP_UP_THRESHOLD_MINOR": "5000",
		"CHAIN_READY_SCAN_MAX_AGE":         "3m",
		"CHAIN_READY_SWEEP_MAX_AGE":        "45s",
	}
	cfg, err := gatewayConfigFromEnv(func(key string) string { return env[key] })
	if err != nil {
		t.Fatalf("gatewayConfigFromEnv: %v", err)
	}
	if cfg.DefaultTenant != "t9" || cfg.DefaultCurrency != "USD" {
		t.Fatalf("tenant/currency overrides not applied: %+v", cfg)
	}
	if cfg.RateLimits.User.RatePerSecond != 5 || cfg.RateLimits.User.Burst != 7 {
		t.Fatalf("user limit override not applied: %+v", cfg.RateLimits.User)
	}
	if cfg.AuthRateLimit.RatePerSecond != 2 || cfg.AuthRateLimit.Burst != 3 {
		t.Fatalf("auth limit override not applied: %+v", cfg.AuthRateLimit)
	}
	if cfg.AdminToken != "admin-secret" || cfg.AdminActor != "gateway-ops" {
		t.Fatalf("admin config override not applied: token=%q actor=%q", cfg.AdminToken, cfg.AdminActor)
	}
	if cfg.WithdrawStepUpThresholdMinor != 5000 {
		t.Fatalf("withdraw step-up threshold = %d, want 5000", cfg.WithdrawStepUpThresholdMinor)
	}
	if cfg.ChainReadyScanMaxAge != 3*time.Minute || cfg.ChainReadySweepMaxAge != 45*time.Second {
		t.Fatalf("chain ready windows = %v/%v, want 3m/45s", cfg.ChainReadyScanMaxAge, cfg.ChainReadySweepMaxAge)
	}
}

func TestGatewayConfigChainReadyDefaults(t *testing.T) {
	cfg, err := gatewayConfigFromEnv(emptyEnv)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ChainReadyScanMaxAge != gateway.DefaultChainReadyMaxAge || cfg.ChainReadySweepMaxAge != gateway.DefaultChainReadyMaxAge {
		t.Fatalf("chain ready defaults = %v/%v, want %v", cfg.ChainReadyScanMaxAge, cfg.ChainReadySweepMaxAge, gateway.DefaultChainReadyMaxAge)
	}
}

func TestGatewayConfigChainReadyRejectsInvalidValues(t *testing.T) {
	for _, env := range []map[string]string{
		{"CHAIN_READY_SCAN_MAX_AGE": "soon"},
		{"CHAIN_READY_SCAN_MAX_AGE": "0"},
		{"CHAIN_READY_SCAN_MAX_AGE": "-5m"},
		{"CHAIN_READY_SWEEP_MAX_AGE": "10"},
		{"CHAIN_READY_SWEEP_MAX_AGE": "-1s"},
	} {
		if _, err := gatewayConfigFromEnv(func(key string) string { return env[key] }); err == nil {
			t.Fatalf("expected error for %v", env)
		}
	}
}

func TestGatewayConfigFromEnvInvalidLimit(t *testing.T) {
	for key, value := range map[string]string{
		"GATEWAY_RATE_IP_BURST":            "zero",
		"GATEWAY_AUTH_RATE_BURST":          "0",
		"GATEWAY_AUTH_RATE_PER_SECOND":     "fast",
		"WITHDRAW_STEP_UP_THRESHOLD_MINOR": "-1",
	} {
		env := map[string]string{key: value}
		if _, err := gatewayConfigFromEnv(func(key string) string { return env[key] }); err == nil {
			t.Fatalf("expected error for %s=%q", key, value)
		}
	}
}

func TestDatabasesFromEnvDefaultsAndOverrides(t *testing.T) {
	dsns := databasesFromEnv(emptyEnv)
	for _, name := range []string{"auth", "deposit", "withdraw", "game", "promo", "lobby", "vip", "risk", "responsible"} {
		if !strings.Contains(dsns[name], "search_path="+name) {
			t.Fatalf("default %s DSN missing schema: %q", name, dsns[name])
		}
	}
	if !strings.Contains(dsns["agent"], "search_path=agent,game") {
		t.Fatalf("agent DSN must read agent and game schemas: %q", dsns["agent"])
	}
	if dsns["ledger"] == "" {
		t.Fatal("default ledger DSN is empty")
	}
	env := map[string]string{
		"GAME_DATABASE_URL":        "postgres://example/game",
		"RESPONSIBLE_DATABASE_URL": "postgres://example/responsible",
	}
	overridden := databasesFromEnv(func(key string) string { return env[key] })
	if got := overridden["game"]; got != "postgres://example/game" {
		t.Fatalf("game DSN override = %q", got)
	}
	if got := overridden["responsible"]; got != "postgres://example/responsible" {
		t.Fatalf("responsible DSN override = %q", got)
	}
}

func TestComplianceConfigFromEnv(t *testing.T) {
	env := map[string]string{
		"COMPLIANCE_MIN_KYC_LEVEL": "2", "COMPLIANCE_REQUIRE_2FA": "true",
		"COMPLIANCE_MAX_PER_TX_MINOR": "10000", "COMPLIANCE_MAX_DAILY_MINOR": "50000",
		"COMPLIANCE_MAX_PER_WINDOW": "3",
	}
	cfg, err := complianceConfigFromEnv(func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MinKYCLevel != 2 || !cfg.Require2FA || cfg.MaxPerTxMinor != 10000 || cfg.MaxDailyMinor != 50000 || cfg.MaxPerWindow != 3 {
		t.Fatalf("compliance config = %+v", cfg)
	}
	env["APP_ENV"] = "production"
	delete(env, "COMPLIANCE_MAX_DAILY_MINOR")
	if _, err := complianceConfigFromEnv(func(key string) string { return env[key] }); err == nil {
		t.Fatal("production without withdrawal limits must fail")
	}
	env["COMPLIANCE_MAX_DAILY_MINOR"] = "50000"
	if _, err := complianceConfigFromEnv(func(key string) string { return env[key] }); err != nil {
		t.Fatalf("configured production compliance: %v", err)
	}
}

func TestNewHTTPServerCarriesHandlerAndTimeouts(t *testing.T) {
	handler := http.NewServeMux()
	srv := newHTTPServer("127.0.0.1:0", handler)
	if srv.Handler != handler {
		t.Fatal("handler not attached")
	}
	if srv.ReadHeaderTimeout != 5*time.Second || srv.ReadTimeout != 15*time.Second ||
		srv.WriteTimeout != 30*time.Second || srv.IdleTimeout != 60*time.Second {
		t.Fatalf("unexpected HTTP timeouts: %+v", srv)
	}
}

func TestLoadServiceConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"listenAddress":"127.0.0.1:8080"}`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := loadServiceConfig(func(key string) string {
		if key == "CONFIG_FILE" {
			return path
		}
		return ""
	})
	if err != nil {
		t.Fatalf("loadServiceConfig: %v", err)
	}
	if cfg.ListenAddress != "127.0.0.1:8080" {
		t.Fatalf("listen address = %q", cfg.ListenAddress)
	}

	if _, err := loadServiceConfig(func(key string) string {
		if key == "CONFIG_FILE" {
			return filepath.Join(t.TempDir(), "missing.json")
		}
		return ""
	}); err == nil {
		t.Fatal("expected error for missing config file")
	}
}

func TestRunServesUntilContextCancel(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	srv := newHTTPServer(ln.Addr().String(), mux)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	result := make(chan error, 1)
	go func() { result <- run(ctx, srv, ln, logger) }()

	resp, err := http.Get("http://" + ln.Addr().String() + "/healthz")
	if err != nil {
		t.Fatalf("get healthz: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz status = %d", resp.StatusCode)
	}

	cancel()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("run returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run did not return after context cancel")
	}
}
