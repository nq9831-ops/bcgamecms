package approval

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testDSN() string {
	if v := os.Getenv("TEST_DATABASE_URL"); v != "" {
		return v
	}
	return "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
}

func newTestEnv(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	ctx := context.Background()
	const schema = "w0_approval"
	cfg, err := pgxpool.ParseConfig(testDSN())
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatalf("ping: %v", err)
	}
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		pool.Close()
		t.Fatalf("reset schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
		pool.Close()
	})
	body, err := os.ReadFile("../../db/admin/migrations/005_approvals.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	if _, err := pool.Exec(ctx, string(body)); err != nil {
		t.Fatalf("apply migration: %v", err)
	}
	return pool, schema
}

func seedFlow(t *testing.T, pool *pgxpool.Pool, code string, version int, steps string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO approval_flows (flow_code, version, steps, sla_minutes) VALUES ($1,$2,$3::jsonb,60)`,
		code, version, steps); err != nil {
		t.Fatalf("seed flow: %v", err)
	}
}
