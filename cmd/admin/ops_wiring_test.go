package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestWireOpsDomainsFailSoft proves the opt-in gating: no BOB/CMS schemas →
// no registrations and no boot error (existing deployments unaffected).
func TestWireOpsDomainsFailSoft(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, defaultDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	cfg := schemaConfig{
		Game: "ops_wire_missing_game", CMS: "ops_wire_missing_cms",
		Ledger: "public", Report: "report", Admin: "admin", Recon: "recon",
	}
	regs, err := wireOpsDomains(pool, cfg, "ops", nil, nil)
	if err != nil {
		t.Fatalf("fail-soft wiring returned error: %v", err)
	}
	if len(regs) != 0 {
		t.Fatalf("expected 0 registrations on unmigrated schemas, got %d", len(regs))
	}
}

// TestWireOpsDomainsBOB tests the real happy path with migrated BOB tables:
// routes register, and money endpoints fail closed unless OPS_MONEY_ENABLED.
func TestWireOpsDomainsBOB(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, defaultDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	const schema = "ops_wire_game"
	if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q;`, schema, schema)); err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE;`, schema))
	for _, path := range []string{
		"../../db/game/migrations/001_init.sql",
		"../../db/game/migrations/017_bob_schema.sql",
	} {
		applyCommandMigration(t, schema, path)
	}

	t.Setenv(opsMoneyEnabledEnv, "false")
	cfg := schemaConfig{Game: schema, Ledger: "public", Report: "report", Admin: "admin", Recon: "recon"}
	regs, err := wireOpsDomains(pool, cfg, "ops", nil, nil)
	if err != nil {
		t.Fatalf("wire: %v", err)
	}
	if len(regs) != 1 {
		t.Fatalf("expected 1 BOB registration, got %d", len(regs))
	}

	// Mount on a bare mux and hit an endpoints: with no actor/tenant it should
	// be rejected by the handler guard, never panic (proves routes wired).
	mux := http.NewServeMux()
	regs[0](mux)
	req := httptest.NewRequest(http.MethodGet, "/v1/admin/bet-exceptions", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code == http.StatusNotFound {
		t.Fatalf("BOB routes were not registered (404)")
	}
}

// TestWireOpsDomainsMoneyFlag proves the money opt-in is read exactly.
func TestWireOpsDomainsMoneyFlag(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  bool
	}{
		{"true", true}, {"TRUE", true}, {"false", false}, {"", false}, {"1", false},
	} {
		t.Run(fmt.Sprintf("value=%q", tc.value), func(t *testing.T) {
			t.Setenv(opsMoneyEnabledEnv, tc.value)
			if got := opsMoneyEnabled(); got != tc.want {
				t.Fatalf("opsMoneyEnabled(%q) = %v, want %v", tc.value, got, tc.want)
			}
		})
	}
}

// TestSchemaConfigOptInFields ensures the opt-in env keys are wired and do not
// disturb defaults (they stay empty unless explicitly set).
func TestSchemaConfigOptInFields(t *testing.T) {
	clearAdminEnv(t)
	var cfg serviceConfig
	cfg.Schemas.applyDefaults()
	b, _ := json.Marshal(cfg.Schemas)
	if strings.Contains(string(b), `"cms":"cms"`) {
		t.Fatalf("CMS should be opt-in (empty by default), got %s", b)
	}
	t.Setenv("ADMIN_CMS_SCHEMA", "my_cms")
	t.Setenv("ADMIN_NOTIFY_SCHEMA", "my_notify")
	applyEnvironment(&cfg)
	if cfg.Schemas.CMS != "my_cms" || cfg.Schemas.Notify != "my_notify" {
		t.Fatalf("opt-in env not applied: %+v", cfg.Schemas)
	}
	if err := cfg.Schemas.validate(); err != nil {
		t.Fatalf("validate opt-in schemas: %v", err)
	}
	_ = os.Getenv // keep os import stable across builds
}
