package main

import (
	"testing"
	"time"
)

const validGamedConfig = `{
  "version": 1,
  "databaseUrl": "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable",
  "schemas": {"game": "gamed_game", "ledger": "gamed_ledger"},
  "tenantId": "t1",
  "tick": "1s",
  "tables": [{"id": "table-1", "gameId": "dice.sicbo", "roundInterval": "30s", "bettingWindow": "20s"}]
}`

func TestLoadConfig(t *testing.T) {
	cfg, err := loadConfig(func(key string) string {
		if key == "SERVICE_CONFIG" {
			return validGamedConfig
		}
		return ""
	})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.Version != 1 || cfg.DatabaseURL == "" || cfg.Schemas.Game != "gamed_game" || cfg.Schemas.Ledger != "gamed_ledger" || cfg.TenantID != "t1" {
		t.Fatalf("config = %+v", cfg)
	}
	if time.Duration(cfg.Tick) != time.Second || len(cfg.Tables) != 1 {
		t.Fatalf("tick/tables = %v/%v", cfg.Tick, cfg.Tables)
	}
	table := cfg.Tables[0]
	if table.ID != "table-1" || table.GameID != "dice.sicbo" ||
		time.Duration(table.RoundInterval) != 30*time.Second || time.Duration(table.BettingWindow) != 20*time.Second {
		t.Fatalf("table = %+v", table)
	}
}

func TestLoadConfigAppliesEnvironmentOverrides(t *testing.T) {
	env := map[string]string{
		"SERVICE_CONFIG": validGamedConfig,
		"DATABASE_URL":   "postgres://override",
		"GAME_SCHEMA":    "custom_game",
		"LEDGER_SCHEMA":  "custom_ledger",
		"TENANT_ID":      "tenant-override",
		"TICK":           "250ms",
	}
	cfg, err := loadConfig(func(key string) string { return env[key] })
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.DatabaseURL != "postgres://override" || cfg.Schemas.Game != "custom_game" || cfg.Schemas.Ledger != "custom_ledger" ||
		cfg.TenantID != "tenant-override" || time.Duration(cfg.Tick) != 250*time.Millisecond {
		t.Fatalf("overridden config = %+v", cfg)
	}
}

func TestLoadConfigRejectsInvalidInput(t *testing.T) {
	tests := []struct {
		name string
		json string
	}{
		{name: "missing tables", json: `{"version":1,"databaseUrl":"postgres://db","schemas":{"game":"game","ledger":"ledger"},"tenantId":"t1","tick":"1s","tables":[]}`},
		{name: "invalid interval", json: `{"version":1,"databaseUrl":"postgres://db","schemas":{"game":"game","ledger":"ledger"},"tenantId":"t1","tick":"1s","tables":[{"id":"table-1","gameId":"dice.sicbo","roundInterval":"nope","bettingWindow":"20s"}]}`},
		{name: "non positive interval", json: `{"version":1,"databaseUrl":"postgres://db","schemas":{"game":"game","ledger":"ledger"},"tenantId":"t1","tick":"1s","tables":[{"id":"table-1","gameId":"dice.sicbo","roundInterval":"0s","bettingWindow":"20s"}]}`},
		{name: "betting window exceeds interval", json: `{"version":1,"databaseUrl":"postgres://db","schemas":{"game":"game","ledger":"ledger"},"tenantId":"t1","tick":"1s","tables":[{"id":"table-1","gameId":"dice.sicbo","roundInterval":"30s","bettingWindow":"30s"}]}`},
		{name: "unsupported version", json: `{"version":2,"databaseUrl":"postgres://db","schemas":{"game":"game","ledger":"ledger"},"tenantId":"t1","tick":"1s","tables":[{"id":"table-1","gameId":"dice.sicbo","roundInterval":"30s","bettingWindow":"20s"}]}`},
		{name: "duplicate table", json: `{"version":1,"databaseUrl":"postgres://db","schemas":{"game":"game","ledger":"ledger"},"tenantId":"t1","tick":"1s","tables":[{"id":"table-1","gameId":"dice.sicbo","roundInterval":"30s","bettingWindow":"20s"},{"id":"table-1","gameId":"dice.sicbo","roundInterval":"30s","bettingWindow":"20s"}]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadConfig(func(key string) string {
				if key == "SERVICE_CONFIG" {
					return tt.json
				}
				return ""
			})
			if err == nil {
				t.Fatal("invalid config must be rejected")
			}
		})
	}
}

func TestLoadConfigRejectsInvalidTickOverride(t *testing.T) {
	_, err := loadConfig(func(key string) string {
		switch key {
		case "SERVICE_CONFIG":
			return validGamedConfig
		case "TICK":
			return "invalid"
		default:
			return ""
		}
	})
	if err == nil {
		t.Fatal("invalid tick override must be rejected")
	}
}

func TestBuildOrchestratorRejectsUnknownGame(t *testing.T) {
	cfg, err := loadConfig(func(key string) string {
		if key == "SERVICE_CONFIG" {
			return validGamedConfig
		}
		return ""
	})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	cfg.Tables[0].GameID = "unknown.game"
	registry := pluginRegistryForTest()
	if _, err := buildOrchestrator(cfg, nil, nil, registry, time.Now); err == nil {
		t.Fatal("unknown game must be rejected")
	}
}
