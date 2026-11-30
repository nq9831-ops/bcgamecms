package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const validConfigJSON = `{"version":1,"databaseUrl":"postgres://postgres@127.0.0.1:54329/bcgame_test_game?sslmode=disable","schemas":{"deposit":"deposit","withdraw":"withdraw","game":"game","notify":"notify","recon":"recon","ledger":"public","auth":"auth"},"intervals":{"depositRetry":"60s","settlementSweep":"30s","betRecovery":"5s","notifyDispatch":"15s","notifyFanout":"60s","integrity":"24h","depositSweep":"2m","payoutPoll":"30s","kycExpiry":"1h","kycGC":"24h"},"tenants":["t1"]}`

func TestLoadConfigDefaultsBetRecoveryForExistingConfig(t *testing.T) {
	raw := strings.Replace(validConfigJSON, `"betRecovery":"5s",`, "", 1)
	cfg, err := loadConfigFromJSON([]byte(raw), nil)
	if err != nil {
		t.Fatalf("existing config without betRecovery must remain valid: %v", err)
	}
	if cfg.Intervals.BetRecovery != 30*time.Second {
		t.Fatalf("default bet recovery interval = %v, want 30s", cfg.Intervals.BetRecovery)
	}
	if cfg.Schemas.Promo != "promo" {
		t.Fatalf("default promo schema = %q, want promo", cfg.Schemas.Promo)
	}
}

func TestLoadConfigDefaultsSlotRecoveryForExistingConfig(t *testing.T) {
	cfg, err := loadConfigFromJSON([]byte(validConfigJSON), nil)
	if err != nil {
		t.Fatalf("existing config without slotRecovery must remain valid: %v", err)
	}
	if cfg.Intervals.SlotRecovery != 30*time.Second {
		t.Fatalf("default slot recovery interval = %v, want 30s", cfg.Intervals.SlotRecovery)
	}
}

func TestLoadConfigSlotRecoveryEnvironmentOverride(t *testing.T) {
	values := map[string]string{
		"SERVICE_CONFIG":                   validConfigJSON,
		"SCHEDULER_INTERVAL_SLOT_RECOVERY": "7s",
	}
	cfg, err := LoadConfig(func(key string) string { return values[key] }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Intervals.SlotRecovery != 7*time.Second {
		t.Fatalf("slot recovery interval = %v, want 7s", cfg.Intervals.SlotRecovery)
	}
}

func TestLoadConfigDefaultsRoundAdvanceForExistingConfig(t *testing.T) {
	cfg, err := loadConfigFromJSON([]byte(validConfigJSON), nil)
	if err != nil {
		t.Fatalf("existing config without roundAdvance must remain valid: %v", err)
	}
	if cfg.Intervals.RoundAdvance != 10*time.Second {
		t.Fatalf("default round advance interval = %v, want 10s", cfg.Intervals.RoundAdvance)
	}
}

func TestLoadConfigRoundAdvanceFromJSON(t *testing.T) {
	raw := strings.Replace(validConfigJSON, `"betRecovery":"5s",`, `"betRecovery":"5s","roundAdvance":"45s",`, 1)
	cfg, err := loadConfigFromJSON([]byte(raw), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Intervals.RoundAdvance != 45*time.Second {
		t.Fatalf("round advance interval = %v, want 45s", cfg.Intervals.RoundAdvance)
	}
}

func TestLoadConfigRoundAdvanceEnvironmentOverride(t *testing.T) {
	values := map[string]string{
		"SERVICE_CONFIG":                   validConfigJSON,
		"SCHEDULER_INTERVAL_ROUND_ADVANCE": "7s",
	}
	cfg, err := LoadConfig(func(key string) string { return values[key] }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Intervals.RoundAdvance != 7*time.Second {
		t.Fatalf("round advance interval = %v, want 7s", cfg.Intervals.RoundAdvance)
	}
}

func TestLoadConfigRejectsNonPositiveRoundAdvance(t *testing.T) {
	for _, raw := range []string{
		strings.Replace(validConfigJSON, `"betRecovery":"5s",`, `"betRecovery":"5s","roundAdvance":"0s",`, 1),
		strings.Replace(validConfigJSON, `"betRecovery":"5s",`, `"betRecovery":"5s","roundAdvance":"-1s",`, 1),
		strings.Replace(validConfigJSON, `"betRecovery":"5s",`, `"betRecovery":"5s","roundAdvance":"soon",`, 1),
	} {
		if _, err := loadConfigFromJSON([]byte(raw), nil); err == nil {
			t.Fatalf("expected rejection for %s", raw)
		}
	}
}

func TestLoadConfigValidationAndEnvOverride(t *testing.T) {
	cfg, err := loadConfigFromJSON([]byte(validConfigJSON), map[string]string{"SCHEDULER_INTERVAL_NOTIFY_DISPATCH": "2s"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Version != 1 || cfg.Intervals.NotifyDispatch != 2*time.Second {
		t.Fatalf("version/interval = %d/%v", cfg.Version, cfg.Intervals.NotifyDispatch)
	}
	if _, err := loadConfigFromJSON([]byte(strings.Replace(validConfigJSON, `"version":1`, `"version":2`, 1)), nil); err == nil {
		t.Fatal("version must fail")
	}
}

func TestLoadConfigEnvironmentOverrides(t *testing.T) {
	env := map[string]string{
		"SCHEDULER_DATABASE_URL":           "postgres://other/db",
		"SCHEDULER_SCHEMA_DEPOSIT":         "dep_2",
		"SCHEDULER_SCHEMA_WITHDRAW":        "wd_2",
		"SCHEDULER_SCHEMA_GAME":            "game_2",
		"SCHEDULER_SCHEMA_PROMO":           "promo_2",
		"SCHEDULER_SCHEMA_NOTIFY":          "notify_2",
		"SCHEDULER_SCHEMA_RECON":           "recon_2",
		"SCHEDULER_SCHEMA_LEDGER":          "ledger_2",
		"SCHEDULER_INTERVAL_DEPOSIT_RETRY": "2m",
		"SCHEDULER_INTERVAL_BET_RECOVERY":  "5s",
		"SCHEDULER_TENANTS":                " t1, t2,t1 ",
	}
	cfg, err := loadConfigFromJSON([]byte(validConfigJSON), env)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DatabaseURL != env["SCHEDULER_DATABASE_URL"] || cfg.Schemas != (Schemas{Deposit: "dep_2", Withdraw: "wd_2", Game: "game_2", Promo: "promo_2", Notify: "notify_2", Recon: "recon_2", Ledger: "ledger_2", Auth: "auth", Responsible: "responsible"}) {
		t.Fatalf("overrides not applied: %+v", cfg)
	}
	if cfg.Intervals.DepositRetry != 2*time.Minute || cfg.Intervals.BetRecovery != 5*time.Second || !reflect.DeepEqual(cfg.Tenants, []string{"t1", "t2"}) {
		t.Fatalf("interval/tenants = %v/%v", cfg.Intervals.DepositRetry, cfg.Tenants)
	}
}

func TestLoadConfigW24DefaultsAndEnvironmentOverrides(t *testing.T) {
	withoutAuth := strings.Replace(validConfigJSON, `,"auth":"auth"`, "", 1)
	cfg, err := loadConfigFromJSON([]byte(withoutAuth), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Schemas.Auth != "auth" {
		t.Fatalf("auth schema = %q, want auth", cfg.Schemas.Auth)
	}

	env := map[string]string{
		"SCHEDULER_SCHEMA_AUTH":            "auth_2",
		"SCHEDULER_DEPOSIT_URL":            "https://deposit.example/base/",
		"SCHEDULER_WITHDRAW_URL":           "https://withdraw.example",
		"SCHEDULER_AUTH_URL":               "https://auth.example",
		"SCHEDULER_ADMIN_TOKEN":            "scheduler-secret",
		"SCHEDULER_INTERVAL_DEPOSIT_SWEEP": "3m",
		"SCHEDULER_INTERVAL_PAYOUT_POLL":   "45s",
		"SCHEDULER_INTERVAL_KYC_EXPIRY":    "2h",
		"SCHEDULER_INTERVAL_KYC_GC":        "12h",
		"SCHEDULER_HTTP_JOBS":              `[{"name":"custom","method":"post","url":"https://jobs.example/run","interval":"5m","body":{"tenant_id":"t1"},"tenant_id":"t1"}]`,
	}
	cfg, err = loadConfigFromJSON([]byte(validConfigJSON), env)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Schemas.Auth != "auth_2" || cfg.Services.DepositURL != "https://deposit.example/base" || cfg.Services.WithdrawURL != "https://withdraw.example" || cfg.Services.AuthURL != "https://auth.example" || cfg.Services.AdminToken != "scheduler-secret" {
		t.Fatalf("W24 schema/services overrides not applied: %+v", cfg)
	}
	if cfg.Intervals.DepositSweep != 3*time.Minute || cfg.Intervals.PayoutPoll != 45*time.Second || cfg.Intervals.KYCExpiry != 2*time.Hour || cfg.Intervals.KYCGC != 12*time.Hour {
		t.Fatalf("W24 interval overrides not applied: %+v", cfg.Intervals)
	}
	if len(cfg.HTTPJobs) != 1 {
		t.Fatalf("http jobs = %+v", cfg.HTTPJobs)
	}
	job := cfg.HTTPJobs[0]
	if job.Name != "custom" || job.Method != "POST" || job.URL != "https://jobs.example/run" || job.Interval != 5*time.Minute || job.TenantID != "t1" || string(job.Body) != `{"tenant_id":"t1"}` {
		t.Fatalf("http job = %+v", job)
	}
}

func TestLoadConfigReadsW24Environment(t *testing.T) {
	values := map[string]string{
		"SERVICE_CONFIG":                   validConfigJSON,
		"SCHEDULER_DEPOSIT_URL":            "https://deposit.example",
		"SCHEDULER_ADMIN_TOKEN":            "scheduler-secret",
		"SCHEDULER_INTERVAL_DEPOSIT_SWEEP": "3m",
	}
	cfg, err := LoadConfig(func(key string) string { return values[key] }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Services.DepositURL != "https://deposit.example" || cfg.Services.AdminToken != "scheduler-secret" || cfg.Intervals.DepositSweep != 3*time.Minute {
		t.Fatalf("W24 environment not loaded: %+v", cfg)
	}
}

func TestLoadConfigResponsibleSchemaDefaultAndOverrides(t *testing.T) {
	// Existing configs without the responsible key keep working.
	cfg, err := loadConfigFromJSON([]byte(validConfigJSON), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Schemas.Responsible != "responsible" {
		t.Fatalf("default responsible schema = %q, want responsible", cfg.Schemas.Responsible)
	}

	raw := strings.Replace(validConfigJSON, `"auth":"auth"`, `"auth":"auth","responsible":"rg_2"`, 1)
	cfg, err = loadConfigFromJSON([]byte(raw), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Schemas.Responsible != "rg_2" {
		t.Fatalf("json responsible schema = %q, want rg_2", cfg.Schemas.Responsible)
	}

	values := map[string]string{
		"SERVICE_CONFIG":               validConfigJSON,
		"SCHEDULER_SCHEMA_RESPONSIBLE": "rg_3",
	}
	cfg, err = LoadConfig(func(key string) string { return values[key] }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Schemas.Responsible != "rg_3" {
		t.Fatalf("env responsible schema = %q, want rg_3", cfg.Schemas.Responsible)
	}

	if _, err := loadConfigFromJSON([]byte(strings.Replace(validConfigJSON, `"auth":"auth"`, `"auth":"auth","responsible":"bad-schema"`, 1)), nil); err == nil {
		t.Fatal("expected invalid responsible schema rejection")
	}
	if _, err := loadConfigFromJSON([]byte(validConfigJSON), map[string]string{"SCHEDULER_SCHEMA_RESPONSIBLE": "bad-schema"}); err == nil {
		t.Fatal("expected invalid responsible schema environment rejection")
	}
}

func TestLoadConfigRejectsInvalidValues(t *testing.T) {
	tests := map[string]string{
		"invalid json":         `{`,
		"missing database":     strings.Replace(validConfigJSON, `"databaseUrl":"postgres://postgres@127.0.0.1:54329/bcgame_test_game?sslmode=disable"`, `"databaseUrl":""`, 1),
		"schema injection":     strings.Replace(validConfigJSON, `"deposit":"deposit"`, `"deposit":"deposit;drop"`, 1),
		"schema leading digit": strings.Replace(validConfigJSON, `"deposit":"deposit"`, `"deposit":"1deposit"`, 1),
		"zero interval":        strings.Replace(validConfigJSON, `"depositRetry":"60s"`, `"depositRetry":"0s"`, 1),
		"negative interval":    strings.Replace(validConfigJSON, `"depositRetry":"60s"`, `"depositRetry":"-1s"`, 1),
		"invalid interval":     strings.Replace(validConfigJSON, `"depositRetry":"60s"`, `"depositRetry":"soon"`, 1),
		"missing tenants":      strings.Replace(validConfigJSON, `"tenants":["t1"]`, `"tenants":[]`, 1),
		"blank tenant":         strings.Replace(validConfigJSON, `"t1"`, `" "`, 1),
	}
	for name, raw := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := loadConfigFromJSON([]byte(raw), nil); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestLoadConfigRejectsInvalidEnvironmentOverrides(t *testing.T) {
	for key, value := range map[string]string{
		"SCHEDULER_SCHEMA_AUTH":               "bad-schema",
		"SCHEDULER_SCHEMA_RECON":              "bad-schema",
		"SCHEDULER_INTERVAL_NOTIFY_FANOUT":    "invalid",
		"SCHEDULER_INTERVAL_SETTLEMENT_SWEEP": "0s",
		"SCHEDULER_INTERVAL_BET_RECOVERY":     "0s",
		"SCHEDULER_INTERVAL_SLOT_RECOVERY":    "0s",
		"SCHEDULER_INTERVAL_ROUND_ADVANCE":    "0s",
		"SCHEDULER_INTERVAL_DEPOSIT_SWEEP":    "invalid",
		"SCHEDULER_INTERVAL_PAYOUT_POLL":      "0s",
		"SCHEDULER_INTERVAL_KYC_EXPIRY":       "-1s",
		"SCHEDULER_INTERVAL_KYC_GC":           "0s",
		"SCHEDULER_DEPOSIT_URL":               "ftp://deposit.example",
		"SCHEDULER_WITHDRAW_URL":              "not-a-url",
		"SCHEDULER_AUTH_URL":                  "https://",
		"SCHEDULER_HTTP_JOBS":                 `{`,
		"SCHEDULER_TENANTS":                   "t1, ,t2",
	} {
		t.Run(key, func(t *testing.T) {
			if _, err := loadConfigFromJSON([]byte(validConfigJSON), map[string]string{key: value}); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestLoadConfigRejectsInvalidHTTPJobs(t *testing.T) {
	for name, raw := range map[string]string{
		"missing name":     `[{"method":"GET","url":"https://jobs.example","interval":"1m"}]`,
		"missing method":   `[{"name":"job","url":"https://jobs.example","interval":"1m"}]`,
		"invalid method":   `[{"name":"job","method":"BAD METHOD","url":"https://jobs.example","interval":"1m"}]`,
		"invalid url":      `[{"name":"job","method":"GET","url":"file:///tmp/job","interval":"1m"}]`,
		"invalid interval": `[{"name":"job","method":"GET","url":"https://jobs.example","interval":"0s"}]`,
		"duplicate name":   `[{"name":"job","method":"GET","url":"https://jobs.example","interval":"1m"},{"name":"job","method":"GET","url":"https://jobs.example","interval":"1m"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := loadConfigFromJSON([]byte(validConfigJSON), map[string]string{"SCHEDULER_HTTP_JOBS": raw}); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestLoadConfigRejectsUnsafeServiceBaseURLs(t *testing.T) {
	tests := []struct {
		name  string
		key   string
		value string
	}{
		{name: "deposit query", key: "SCHEDULER_DEPOSIT_URL", value: "https://deposit.example?region=cn"},
		{name: "withdraw fragment", key: "SCHEDULER_WITHDRAW_URL", value: "https://withdraw.example/#fragment"},
		{name: "auth userinfo", key: "SCHEDULER_AUTH_URL", value: "https://user:pass@auth.example"},
		{name: "empty query", key: "SCHEDULER_WITHDRAW_URL", value: "https://withdraw.example?"},
		{name: "empty fragment", key: "SCHEDULER_AUTH_URL", value: "https://auth.example#"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{tc.key: tc.value, "SCHEDULER_ADMIN_TOKEN": "scheduler-secret"}
			if _, err := loadConfigFromJSON([]byte(validConfigJSON), env); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestLoadConfigRequiresAdminTokenForInternalServices(t *testing.T) {
	if _, err := loadConfigFromJSON([]byte(validConfigJSON), map[string]string{"SCHEDULER_DEPOSIT_URL": "https://deposit.example"}); err == nil {
		t.Fatal("expected missing admin token error")
	}
}

func TestLoadConfigRejectsControlCharactersInAdminToken(t *testing.T) {
	for _, token := range []string{"bad\nheader", "bad\rheader", "bad\theader", "bad\x00header"} {
		if _, err := loadConfigFromJSON([]byte(validConfigJSON), map[string]string{
			"SCHEDULER_DEPOSIT_URL": "https://deposit.example",
			"SCHEDULER_ADMIN_TOKEN": token,
		}); err == nil {
			t.Fatalf("expected control-character token %q to fail", token)
		}
	}
}

func TestLoadConfigServiceConfigAndFileArguments(t *testing.T) {
	for _, args := range [][]string{{"--config", "settings.json"}, {"settings.json"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "settings.json")
			if err := os.WriteFile(path, []byte(validConfigJSON), 0o600); err != nil {
				t.Fatal(err)
			}
			getenv := func(key string) string {
				if key == "SERVICE_CONFIG" {
					return validConfigJSON
				}
				return ""
			}
			cfg, err := LoadConfig(getenv, []string{"--config", path})
			if args[0] == "settings.json" {
				cfg, err = LoadConfig(getenv, []string{path})
			}
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Version != 1 || cfg.DatabaseURL == "" {
				t.Fatalf("config = %+v", cfg)
			}
		})
	}
}

func TestLoadConfigRejectsMissingOrConflictingArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"--config"}, {"--config", "a", "b"}, {"a", "b"}, {"--unknown"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			if _, err := LoadConfig(func(string) string { return validConfigJSON }, args); err == nil {
				t.Fatal("expected argument error")
			}
		})
	}
	if _, err := LoadConfig(func(string) string { return "" }, nil); err == nil {
		t.Fatal("expected missing SERVICE_CONFIG error")
	}
}
