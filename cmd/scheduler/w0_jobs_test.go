package main

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// newW0AdminSchema builds an isolated schema with the W0 approval/export
// migrations applied and returns a newPool closure compatible with newW0Jobs.
func newW0AdminSchema(t *testing.T) (string, func(...string) (*pgxpool.Pool, error)) {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		base = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
	}
	schema := fmt.Sprintf("w0_sched_%d", time.Now().UnixNano())
	cfg, err := pgxpool.ParseConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		pool.Close()
		t.Fatalf("ping postgres: %v", err)
	}
	if _, err := pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		pool.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
		pool.Close()
	})
	for _, path := range []string{
		"../../db/admin/migrations/005_approvals.sql",
		"../../db/admin/migrations/006_export_jobs.sql",
	} {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(context.Background(), string(body)); err != nil {
			t.Fatalf("apply %s: %v", path, err)
		}
	}
	newPool := func(schemas ...string) (*pgxpool.Pool, error) { return pool, nil }
	return schema, newPool
}

// TestNewW0JobsRegistersSweeps pins wiring point A5 plus the export-lifecycle
// coordinator: once the admin schema carries the W0 tables, both sweeps are
// registered with the intended cadences.
func TestNewW0JobsRegistersSweeps(t *testing.T) {
	schema, newPool := newW0AdminSchema(t)
	jobs, err := newW0Jobs(newPool, schema, "", discardLogger())
	if err != nil {
		t.Fatalf("newW0Jobs: %v", err)
	}
	if len(jobs) != 2 {
		t.Fatalf("w0 jobs = %d, want 2", len(jobs))
	}
	want := map[string]time.Duration{
		"approvalEscalate": approvalEscalateInterval,
		"exportExpire":     exportExpireInterval,
	}
	for _, job := range jobs {
		interval, ok := want[job.Name()]
		if !ok {
			t.Fatalf("unexpected job %s", job.Name())
		}
		scheduled, ok := job.(intervalJob)
		if !ok {
			t.Fatalf("job %s does not report an interval", job.Name())
		}
		if scheduled.Interval() != interval {
			t.Fatalf("job %s interval = %v, want %v", job.Name(), scheduled.Interval(), interval)
		}
		delete(want, job.Name())
	}
	if len(want) != 0 {
		t.Fatalf("missing jobs: %v", want)
	}
}

// TestW0SweepJobsRunOnMigratedSchema confirms both sweeps execute a real pass
// against the W0 tables (empty tables are a no-op) instead of only constructing.
func TestW0SweepJobsRunOnMigratedSchema(t *testing.T) {
	schema, newPool := newW0AdminSchema(t)
	jobs, err := newW0Jobs(newPool, schema, "", discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range jobs {
		if err := job.Run(context.Background()); err != nil {
			t.Fatalf("job %s run: %v", job.Name(), err)
		}
	}
}

// TestNewW0JobsSkipsUnmigratedSchema proves the fail-soft path: without the
// approvals table the sweeps are disabled rather than aborting scheduler boot.
func TestNewW0JobsSkipsUnmigratedSchema(t *testing.T) {
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		base = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
	}
	schema := fmt.Sprintf("w0_empty_%d", time.Now().UnixNano())
	cfg, err := pgxpool.ParseConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		pool.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
		pool.Close()
	})
	newPool := func(...string) (*pgxpool.Pool, error) { return pool, nil }
	if _, err := newW0Jobs(newPool, schema, "", discardLogger()); err == nil {
		t.Fatal("newW0Jobs succeeded on a schema without approvals, want failure (so newJobs skips the sweeps)")
	}
}
