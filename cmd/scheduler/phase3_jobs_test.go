package main

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// newPhase3Schema builds an isolated schema with the given migrations applied
// and returns a newPool closure compatible with newPhase3Jobs.
func newPhase3Schema(t *testing.T, paths ...string) string {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		base = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
	}
	schema := fmt.Sprintf("p3_sched_%d", time.Now().UnixNano())
	cfg, err := pgxpool.ParseConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
		pool.Close()
	})
	if _, err := pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(context.Background(), string(body)); err != nil {
			t.Fatalf("apply %s: %v", path, err)
		}
	}
	return schema
}

// TestNewPhase3JobsFailSoft: with no Report/Support schemas configured no jobs
// are added — pre-phase3 scheduler configs boot unchanged.
func TestNewPhase3JobsFailSoft(t *testing.T) {
	newPool := func(...string) (*pgxpool.Pool, error) {
		t.Fatal("newPool must not be called without schemas")
		return nil, nil
	}
	cfg := Config{Tenants: []string{"t1"}, Schemas: Schemas{}}
	jobs, err := newPhase3Jobs(context.Background(), newPool, cfg, discardLogger())
	if err != nil {
		t.Fatalf("newPhase3Jobs: %v", err)
	}
	if len(jobs) != 0 {
		t.Fatalf("expected 0 phase3 jobs, got %d", len(jobs))
	}
}

// TestNewPhase3JobsRegistersAll: with migrated report + support schemas, W63
// ETL/quality (2) and W60/W61 CS sweeps (5) are registered.
func TestNewPhase3JobsRegistersAll(t *testing.T) {
	reportSchema := newPhase3Schema(t,
		"../../db/report/migrations/002_metric_definitions.sql",
		"../../db/report/migrations/004_report_layering.sql",
	)
	supportSchema := newPhase3Schema(t,
		"../../db/support/migrations/001_tickets.sql",
		"../../db/support/migrations/002_cs_schema.sql",
	)

	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		base = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
	}
	newPool := func(schemas ...string) (*pgxpool.Pool, error) {
		return pgxpool.New(context.Background(), base)
	}

	cfg := Config{
		Tenants: []string{"t1"},
		Schemas: Schemas{
			Report: reportSchema, Support: supportSchema,
			Deposit: "public", Withdraw: "public", Game: "public", Ledger: "public",
		},
	}
	jobs, err := newPhase3Jobs(context.Background(), newPool, cfg, discardLogger())
	if err != nil {
		t.Fatalf("newPhase3Jobs: %v", err)
	}
	if len(jobs) != 7 {
		t.Fatalf("expected 7 phase3 jobs (w63 etl/quality + 5 CS sweeps), got %d", len(jobs))
	}
	seen := map[string]bool{}
	for _, j := range jobs {
		seen[j.Name()] = true
	}
	for _, want := range []string{"w63Etl", "w63Quality", "csSessionExpire", "csSessionReassign", "csTicketSLA", "csTicketAutoClose", "csFAQExpire"} {
		if !seen[want] {
			t.Fatalf("job %q not registered", want)
		}
	}
}
