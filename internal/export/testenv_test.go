package export

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"bcgame/internal/approval"
)

func testDSN() string {
	if v := os.Getenv("TEST_DATABASE_URL"); v != "" {
		return v
	}
	return "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
}

func newTestEnv(t *testing.T) (*pgxpool.Pool, *approval.Store, string) {
	t.Helper()
	ctx := context.Background()
	const schema = "w0_export"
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
	for _, path := range []string{
		"../../db/admin/migrations/005_approvals.sql",
		"../../db/admin/migrations/006_export_jobs.sql",
	} {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", path, err)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO approval_flows (flow_code, version, steps, sla_minutes)
		VALUES ('export.job',1,'[{"step_no":1,"mode":"any","approvers":["dpo"]}]'::jsonb,60)`); err != nil {
		t.Fatalf("seed flow: %v", err)
	}
	ap, err := approval.NewStore(pool, approval.Config{Schema: schema})
	if err != nil {
		t.Fatalf("approval store: %v", err)
	}
	return pool, ap, schema
}
