package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"

	"bcgame/internal/responsible"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	rgSchema        = "adm_cmd_rg"
	rgGameSchema    = "adm_cmd_rg_game"
	rgDepositSchema = "adm_cmd_rg_deposit"
	rgReportSchema  = "adm_cmd_rg_report"
)

// TestAdminResponsibleWiring proves newHandler builds the responsible service
// from schema-pinned responsible/game/deposit pools: reads and writes land in
// the configured schemas and every request is audited with the operator actor.
func TestAdminResponsibleWiring(t *testing.T) {
	clearAdminEnv(t)
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, defaultDatabaseURL)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("ping postgres: %v", err)
	}

	schemas := []string{rgSchema, rgGameSchema, rgDepositSchema, rgReportSchema}
	for _, schema := range schemas {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q;`, schema, schema)); err != nil {
			t.Fatalf("reset schema %s: %v", schema, err)
		}
	}
	t.Cleanup(func() {
		for _, schema := range schemas {
			if _, err := pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE;`, schema)); err != nil {
				t.Errorf("drop schema %s: %v", schema, err)
			}
		}
	})

	applyCommandMigration(t, rgSchema, "../../db/responsible/migrations/001_init.sql")
	for _, name := range []string{
		"001_init.sql", "002_settlements.sql", "003_tables.sql", "004_active_round_unique.sql",
		"005_table_names.sql", "006_recon_indexes.sql", "007_game_catalog.sql", "008_table_rounds.sql",
		"009_slots.sql", "010_draws.sql", "011_tablegame_recovery.sql", "012_normalize_sicbo_game_id.sql",
		"013_canada28.sql", "014_aviator_racing.sql", "015_draws_table_queries.sql", "016_rg_wager_facts.sql",
	} {
		applyCommandMigration(t, rgGameSchema, "../../db/game/migrations/"+name)
	}
	applyCommandMigration(t, rgDepositSchema, "../../db/deposit/migrations/001_init.sql")
	applyCommandMigration(t, rgDepositSchema, "../../db/deposit/migrations/006_rg_indexes.sql")
	applyCommandMigration(t, rgReportSchema, "../../db/report/migrations/001_admin_audit_logs.sql")

	cfg := serviceConfig{
		Version: 1, ListenAddress: "127.0.0.1:18080", AdminToken: adminToken, AdminActor: "ops-7",
		DatabaseURL: defaultDatabaseURL,
		Schemas: schemaConfig{
			Deposit: rgDepositSchema, Game: rgGameSchema, Report: rgReportSchema, Responsible: rgSchema,
			// Unused by the RG routes; any valid identifier satisfies the stores.
			Withdraw: rgSchema, Auth: rgSchema, Risk: rgSchema, Support: rgSchema,
		},
	}
	handler, err := newHandler(cfg, pool)
	if err != nil {
		t.Fatalf("newHandler: %v", err)
	}
	closer, ok := handler.(io.Closer)
	if !ok {
		t.Fatal("handler must close its pools")
	}
	t.Cleanup(func() { _ = closer.Close() })
	token := "Bearer " + adminToken

	// The status read exercises all three schema-pinned pools.
	rec := serveCommandRequest(t, handler, requestCase{
		method: http.MethodGet, target: "/v1/admin/rg/users/u1?tenant_id=t1", authorization: token,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var status responsible.Status
	decodeCommandJSON(t, rec, &status)
	if status.Currency != "CNY" || len(status.Limits) != 0 || len(status.Restrictions) != 0 {
		t.Fatalf("unexpected initial status: %+v", status)
	}

	// The operator limit lands in the responsible schema with actor and IP.
	rec = serveCommandRequest(t, handler, requestCase{
		method: http.MethodPost, target: "/v1/admin/rg/users/u1/limits",
		body: `{"tenant_id":"t1","currency":"CNY","kind":1,"period":1,"value":100000}`, authorization: token,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("set limit = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var value int64
	if err := pool.QueryRow(ctx, `SELECT value FROM `+rgSchema+`.rg_limit_settings
		WHERE tenant_id='t1' AND user_id='u1' AND currency='CNY' AND kind=1 AND period=1`).Scan(&value); err != nil {
		t.Fatalf("read limit setting: %v", err)
	}
	if value != 100000 {
		t.Fatalf("limit value = %d, want 100000", value)
	}
	var actor, ip string
	if err := pool.QueryRow(ctx, `SELECT actor, ip FROM `+rgSchema+`.rg_events
		WHERE action='limit_admin_set'`).Scan(&actor, &ip); err != nil {
		t.Fatalf("read limit event: %v", err)
	}
	if actor != "ops-7" || ip != "203.0.113.10" {
		t.Fatalf("limit event = (%q, %q), want (ops-7, 203.0.113.10)", actor, ip)
	}

	// Forced cooling-off stores the admin source, reason and operator.
	rec = serveCommandRequest(t, handler, requestCase{
		method: http.MethodPost, target: "/v1/admin/rg/users/u1/cooling-off",
		body: `{"tenant_id":"t1","duration":"7d","reason":"chargeback risk"}`, authorization: token,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("cooling-off = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var restriction responsible.Restriction
	decodeCommandJSON(t, rec, &restriction)
	if restriction.Kind != responsible.RestrictionCooling || restriction.EndsAt == nil {
		t.Fatalf("restriction = %+v, want a timed cooling-off", restriction)
	}
	var source int16
	var reason, createdBy string
	if err := pool.QueryRow(ctx, `SELECT source, reason, created_by FROM `+rgSchema+`.rg_restrictions
		WHERE tenant_id='t1' AND user_id='u1'`).Scan(&source, &reason, &createdBy); err != nil {
		t.Fatalf("read restriction: %v", err)
	}
	if source != 2 || reason != "chargeback risk" || createdBy != "ops-7" {
		t.Fatalf("restriction row = (%d, %q, %q), want (2, chargeback risk, ops-7)", source, reason, createdBy)
	}

	// The follow-up status surfaces the limit and the active restriction.
	rec = serveCommandRequest(t, handler, requestCase{
		method: http.MethodGet, target: "/v1/admin/rg/users/u1?tenant_id=t1", authorization: token,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status after writes = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	decodeCommandJSON(t, rec, &status)
	if len(status.Limits) != 1 || status.Limits[0].Value != 100000 || len(status.Restrictions) != 1 {
		t.Fatalf("status after writes = %+v, want one limit and one restriction", status)
	}

	// A self-excluded user rejects operator writes with 409.
	execCommandSQL(t, rgSchema, `INSERT INTO rg_restrictions
		(id, tenant_id, user_id, kind, starts_at, ends_at, source, reason, created_by)
		VALUES ('se-1', 't1', 'u2', 2, now(), NULL, 1, '', 'u2')`)
	for _, tc := range []requestCase{
		{method: http.MethodPost, target: "/v1/admin/rg/users/u2/limits",
			body: `{"tenant_id":"t1","kind":1,"period":1,"value":1000}`, authorization: token},
		{method: http.MethodPost, target: "/v1/admin/rg/users/u2/cooling-off",
			body: `{"tenant_id":"t1","duration":"24h","reason":"risk"}`, authorization: token},
	} {
		rec := serveCommandRequest(t, handler, tc)
		if rec.Code != http.StatusConflict {
			t.Fatalf("%s = %d, want 409; body=%s", tc.target, rec.Code, rec.Body.String())
		}
		var envelope struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		decodeCommandJSON(t, rec, &envelope)
		if envelope.Error.Code != "RG_RESTRICTION_ACTIVE" {
			t.Fatalf("error code = %q, want RG_RESTRICTION_ACTIVE", envelope.Error.Code)
		}
	}

	// Every request was audited with the operator actor and client IP.
	var count int
	if err := pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT count(*) FROM %q.admin_audit_logs WHERE actor='ops-7' AND ip='203.0.113.10'`, rgReportSchema)).Scan(&count); err != nil {
		t.Fatalf("count audits: %v", err)
	}
	if count != 6 {
		t.Fatalf("audit count = %d, want 6", count)
	}
}
