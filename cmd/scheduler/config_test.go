package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const validConfigJSON = `{"version":1,"databaseUrl":"postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable","schemas":{"deposit":"deposit","withdraw":"withdraw","game":"game","notify":"notify","recon":"recon","ledger":"public"},"intervals":{"depositRetry":"60s","settlementSweep":"30s","notifyDispatch":"15s","notifyFanout":"60s","integrity":"24h"},"tenants":["t1"]}`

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
		"SCHEDULER_SCHEMA_NOTIFY":          "notify_2",
		"SCHEDULER_SCHEMA_RECON":           "recon_2",
		"SCHEDULER_SCHEMA_LEDGER":          "ledger_2",
		"SCHEDULER_INTERVAL_DEPOSIT_RETRY": "2m",
		"SCHEDULER_TENANTS":                " t2, t1,t3 ",
	}
	cfg, err := loadConfigFromJSON([]byte(validConfigJSON), env)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DatabaseURL != env["SCHEDULER_DATABASE_URL"] || cfg.Schemas != (Schemas{"dep_2", "wd_2", "game_2", "notify_2", "recon_2", "ledger_2"}) {
		t.Fatalf("overrides not applied: %+v", cfg)
	}
	if cfg.Intervals.DepositRetry != 2*time.Minute || !reflect.DeepEqual(cfg.Tenants, []string{"t2", "t1", "t3"}) {
		t.Fatalf("interval/tenants = %v/%v", cfg.Intervals.DepositRetry, cfg.Tenants)
	}
}

func TestLoadConfigPreservesUniqueTenantOrderAndTrimsIDs(t *testing.T) {
	raw := strings.Replace(validConfigJSON, `"tenants":["t1"]`, `"tenants":[" t2 ","t1"," t3 "]`, 1)
	cfg, err := loadConfigFromJSON([]byte(raw), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.Tenants, []string{"t2", "t1", "t3"}) {
		t.Fatalf("tenants=%v, want [t2 t1 t3]", cfg.Tenants)
	}
}

func TestLoadConfigRejectsDuplicateTenants(t *testing.T) {
	for name, raw := range map[string]string{
		"json": strings.Replace(validConfigJSON, `"tenants":["t1"]`, `"tenants":["t1"," t1 "]`, 1),
		"env":  validConfigJSON,
	} {
		t.Run(name, func(t *testing.T) {
			env := map[string]string(nil)
			if name == "env" {
				env = map[string]string{"SCHEDULER_TENANTS": "t2, t1,t2 "}
			}
			if _, err := loadConfigFromJSON([]byte(raw), env); err == nil {
				t.Fatal("expected duplicate tenant validation error")
			}
		})
	}
}

func TestLoadConfigRejectsInvalidValues(t *testing.T) {
	tests := map[string]string{
		"invalid json":         `{`,
		"missing database":     strings.Replace(validConfigJSON, `"databaseUrl":"postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"`, `"databaseUrl":""`, 1),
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
		"SCHEDULER_SCHEMA_RECON":              "bad-schema",
		"SCHEDULER_INTERVAL_NOTIFY_FANOUT":    "invalid",
		"SCHEDULER_INTERVAL_SETTLEMENT_SWEEP": "0s",
		"SCHEDULER_TENANTS":                   "t1, ,t2",
	} {
		t.Run(key, func(t *testing.T) {
			if _, err := loadConfigFromJSON([]byte(validConfigJSON), map[string]string{key: value}); err == nil {
				t.Fatal("expected validation error")
			}
		})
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
