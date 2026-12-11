package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestCMSSinkForFallback proves fail-soft: a report schema without the 006
// migration keeps the legacy ODS writer, so stage-2-only deployments do not
// lose CMS impression telemetry.
func TestCMSSinkForFallback(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, defaultDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	if got := cmsSinkFor(ctx, pool, "cms_sink_unmigrated", nil); got == nil {
		t.Fatal("cmsSinkFor returned nil for unmigrated schema")
	} else if _, ok := got.(*opsODSSink); !ok {
		t.Fatalf("expected legacy opsODSSink fallback, got %T", got)
	}
}

// TestCMSSinkForEmitCMS proves that once the 006 migration exists the shared
// W65 sink is selected and stamps source=cms in the frozen ODS table.
func TestCMSSinkForEmitCMS(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, defaultDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	const schema = "cms_sink_w65"
	if _, err := pool.Exec(ctx, `DROP SCHEMA IF EXISTS `+quoteIdent(schema)+` CASCADE; CREATE SCHEMA `+quoteIdent(schema)); err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(context.Background(), `DROP SCHEMA IF EXISTS `+quoteIdent(schema)+` CASCADE`)
	for _, name := range []string{"003_telemetry_ods.sql", "006_telemetry_schema.sql"} {
		applyCommandMigration(t, schema, filepath.Join("..", "..", "db", "report", "migrations", name))
	}

	sink := cmsSinkFor(ctx, pool, schema, nil)
	if sink == nil {
		t.Fatal("cmsSinkFor returned nil for migrated schema")
	}
	if _, ok := sink.(*cmsTelemetrySink); !ok {
		t.Fatalf("expected cmsTelemetrySink on migrated schema, got %T", sink)
	}

	// Emit a known CMS event and assert source=cms was stamped.
	if err := sink.Emit(ctx, "t1", "cms_content_impression", "u1", "d1", "/promo", "cms",
		map[string]any{"content_id": "c1", "action": "impression"}); err != nil {
		t.Fatalf("Emit: %v", err)
	}
	var source, eventName string
	err = pool.QueryRow(ctx, `SELECT source, event_name FROM `+quoteIdent(schema)+`.report_ods_events LIMIT 1`).Scan(&source, &eventName)
	if err != nil {
		t.Fatalf("query ods: %v", err)
	}
	if source != "cms" || eventName != "cms_content_impression" {
		t.Fatalf("got source=%q event=%q, want cms/cms_content_impression", source, eventName)
	}
}

// quoteIdent is a minimal identifier quoter for test schema names.
func quoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}
