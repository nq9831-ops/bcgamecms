package main

import (
	"strings"
	"testing"
)

const minimalConfig = `{"version":1,"listenAddress":"127.0.0.1:18080","adminToken":"secret"}`

func TestLoadConfigDefaults(t *testing.T) {
	clearAdminEnv(t)
	cfg, err := loadConfig(strings.NewReader(minimalConfig))
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Version != 1 || cfg.ListenAddress != "127.0.0.1:18080" || cfg.AdminToken != "secret" {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if cfg.AdminActor != "admin" || cfg.DatabaseURL != defaultDatabaseURL {
		t.Fatalf("unexpected defaults: actor=%q databaseURL=%q", cfg.AdminActor, cfg.DatabaseURL)
	}
	want := schemaConfig{Deposit: "deposit", Withdraw: "withdraw", Recon: "recon", Ledger: "public", Game: "game", Auth: "auth", Report: "report", Admin: "admin", Risk: "risk", Support: "support", Responsible: "responsible"}
	if cfg.Schemas != want {
		t.Fatalf("schemas = %+v, want %+v", cfg.Schemas, want)
	}
	if cfg.PayoutChannels != "sandbox" {
		t.Fatalf("payout channels = %q, want sandbox", cfg.PayoutChannels)
	}
}

func TestLoadConfigExplicitValuesAndEnvironmentOverrides(t *testing.T) {
	clearAdminEnv(t)
	t.Setenv("ADMIN_DATABASE_URL", "postgres://env/db")
	t.Setenv("ADMIN_DEPOSIT_SCHEMA", "env_deposit")
	t.Setenv("ADMIN_WITHDRAW_SCHEMA", "env_withdraw")
	t.Setenv("ADMIN_GAME_SCHEMA", "env_game")
	t.Setenv("ADMIN_AUTH_SCHEMA", "env_auth")
	t.Setenv("ADMIN_REPORT_SCHEMA", "env_report")
	t.Setenv("ADMIN_ADMIN_SCHEMA", "env_admin")
	t.Setenv("ADMIN_RISK_SCHEMA", "env_risk")
	t.Setenv("ADMIN_SUPPORT_SCHEMA", "env_support")
	t.Setenv("ADMIN_RECON_SCHEMA", "env_recon")
	t.Setenv("ADMIN_LEDGER_SCHEMA", "env_ledger")
	t.Setenv("ADMIN_RESPONSIBLE_SCHEMA", "env_responsible")
	t.Setenv("ADMIN_PAYOUT_CHANNELS", "sandbox")
	input := `{"version":1,"listenAddress":"127.0.0.1:1","adminToken":"secret","adminActor":"operator",
		"databaseUrl":"postgres://config/db", "payoutChannels":"sandbox",
		"schemas":{"deposit":"cfg_deposit","withdraw":"cfg_withdraw","recon":"cfg_recon","ledger":"cfg_ledger","game":"cfg_game","auth":"cfg_auth","report":"cfg_report","admin":"cfg_admin","risk":"cfg_risk","support":"cfg_support","responsible":"cfg_responsible"}}`
	cfg, err := loadConfig(strings.NewReader(input))
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.DatabaseURL != "postgres://env/db" || cfg.AdminActor != "operator" {
		t.Fatalf("overrides not applied: %+v", cfg)
	}
	want := schemaConfig{Deposit: "env_deposit", Withdraw: "env_withdraw", Recon: "env_recon", Ledger: "env_ledger", Game: "env_game", Auth: "env_auth", Report: "env_report", Admin: "env_admin", Risk: "env_risk", Support: "env_support", Responsible: "env_responsible"}
	if cfg.Schemas != want {
		t.Fatalf("schemas = %+v, want %+v", cfg.Schemas, want)
	}
}

func TestLoadConfigRejectsInvalidInput(t *testing.T) {
	clearAdminEnv(t)
	cases := map[string]string{
		"unknown field":          `{"version":1,"listenAddress":"127.0.0.1:80","adminToken":"secret","typo":true}`,
		"unknown schema":         `{"version":1,"listenAddress":"127.0.0.1:80","adminToken":"secret","schemas":{"typo":"x"}}`,
		"trailing object":        minimalConfig + `{}`,
		"trailing garbage":       minimalConfig + ` nope`,
		"malformed":              `{"version":`,
		"missing token":          `{"version":1,"listenAddress":"127.0.0.1:80"}`,
		"empty token":            `{"version":1,"listenAddress":"127.0.0.1:80","adminToken":""}`,
		"blank token":            `{"version":1,"listenAddress":"127.0.0.1:80","adminToken":"   "}`,
		"token with space":       `{"version":1,"listenAddress":"127.0.0.1:80","adminToken":"secret token"}`,
		"token with tab":         `{"version":1,"listenAddress":"127.0.0.1:80","adminToken":"secret\ttoken"}`,
		"non-ascii token":        `{"version":1,"listenAddress":"127.0.0.1:80","adminToken":"密钥"}`,
		"wrong version":          `{"version":2,"listenAddress":"127.0.0.1:80","adminToken":"secret"}`,
		"public listen":          `{"version":1,"listenAddress":"0.0.0.0:80","adminToken":"secret"}`,
		"hostname listen":        `{"version":1,"listenAddress":"localhost:80","adminToken":"secret"}`,
		"missing port":           `{"version":1,"listenAddress":"127.0.0.1","adminToken":"secret"}`,
		"zero port":              `{"version":1,"listenAddress":"127.0.0.1:0","adminToken":"secret"}`,
		"leading zero port":      `{"version":1,"listenAddress":"127.0.0.1:080","adminToken":"secret"}`,
		"large port":             `{"version":1,"listenAddress":"127.0.0.1:65536","adminToken":"secret"}`,
		"non-numeric port":       `{"version":1,"listenAddress":"127.0.0.1:http","adminToken":"secret"}`,
		"bad risk schema":        `{"version":1,"listenAddress":"127.0.0.1:80","adminToken":"secret","schemas":{"risk":"bad-schema"}}`,
		"bad admin schema":       `{"version":1,"listenAddress":"127.0.0.1:80","adminToken":"secret","schemas":{"admin":"bad-schema"}}`,
		"bad schema":             `{"version":1,"listenAddress":"127.0.0.1:80","adminToken":"secret","schemas":{"support":"bad-schema"}}`,
		"bad recon schema":       `{"version":1,"listenAddress":"127.0.0.1:80","adminToken":"secret","schemas":{"recon":"bad-schema"}}`,
		"bad ledger schema":      `{"version":1,"listenAddress":"127.0.0.1:80","adminToken":"secret","schemas":{"ledger":"bad-schema"}}`,
		"bad responsible schema": `{"version":1,"listenAddress":"127.0.0.1:80","adminToken":"secret","schemas":{"responsible":"bad-schema"}}`,
		"unknown channel":        `{"version":1,"listenAddress":"127.0.0.1:80","adminToken":"secret","payoutChannels":"acme"}`,
		"empty channels":         `{"version":1,"listenAddress":"127.0.0.1:80","adminToken":"secret","payoutChannels":" , "}`,
		"long schema":            `{"version":1,"listenAddress":"127.0.0.1:80","adminToken":"secret","schemas":{"game":"` + strings.Repeat("a", 64) + `"}}`,
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := loadConfig(strings.NewReader(input)); err == nil {
				t.Fatal("loadConfig succeeded, want error")
			}
		})
	}
}

func TestLoadConfigAcceptsPortBoundaries(t *testing.T) {
	clearAdminEnv(t)
	for _, address := range []string{"127.0.0.1:1", "127.0.0.1:65535"} {
		input := `{"version":1,"listenAddress":"` + address + `","adminToken":"secret"}`
		if _, err := loadConfig(strings.NewReader(input)); err != nil {
			t.Fatalf("loadConfig(%q): %v", address, err)
		}
	}
}

func TestLoadConfigTokenEnvironmentIsNotUsed(t *testing.T) {
	clearAdminEnv(t)
	t.Setenv("ADMIN_TOKEN", "environment-token")
	if _, err := loadConfig(strings.NewReader(`{"version":1,"listenAddress":"127.0.0.1:80"}`)); err == nil {
		t.Fatal("loadConfig succeeded without configured token")
	}
}

func TestNewHandlerErrors(t *testing.T) {
	clearAdminEnv(t)
	if _, err := newHandler(serviceConfig{}, nil); err == nil || !strings.HasPrefix(err.Error(), "admin:") {
		t.Fatalf("newHandler nil pool error = %v, want admin: prefix", err)
	}
	cfg, err := loadConfig(strings.NewReader(minimalConfig))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Schemas.Support = "bad-schema"
	if _, err := newHandler(cfg, nil); err == nil || !strings.HasPrefix(err.Error(), "admin:") {
		t.Fatalf("newHandler invalid schema error = %v, want admin: prefix", err)
	}
}

func clearAdminEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"ADMIN_DATABASE_URL", "ADMIN_DEPOSIT_SCHEMA", "ADMIN_WITHDRAW_SCHEMA", "ADMIN_RECON_SCHEMA", "ADMIN_LEDGER_SCHEMA", "ADMIN_GAME_SCHEMA", "ADMIN_AUTH_SCHEMA", "ADMIN_REPORT_SCHEMA", "ADMIN_ADMIN_SCHEMA", "ADMIN_RISK_SCHEMA", "ADMIN_SUPPORT_SCHEMA", "ADMIN_RESPONSIBLE_SCHEMA", "ADMIN_PAYOUT_CHANNELS", "ADMIN_TOKEN", "DRAW_VAULT_PASSWORD", "ADMIN_CMS_SCHEMA", "ADMIN_NOTIFY_SCHEMA"} {
		t.Setenv(key, "")
	}
}
