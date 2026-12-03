package report

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func setupLayering(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
	}
	const schema = "w0_report"
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		pool.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
		pool.Close()
	})
	for _, path := range []string{
		"../../db/report/migrations/002_metric_definitions.sql",
		"../../db/report/migrations/003_telemetry_ods.sql",
		"../../db/report/migrations/004_report_layering.sql",
	} {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", path, err)
		}
	}
	return pool
}

func TestTelemetryDedupesByEventID(t *testing.T) {
	pool := setupLayering(t)
	ctx := context.Background()
	insert := `INSERT INTO report_ods_events
		(event_id,tenant_id,event_name,device_id,session_id,ts_client,page,module,platform,app_version,locale,currency)
		VALUES ('e1','t1','bet_submit','d1','s1',now(),'betslip','bet','web','1.0.0','zh-CN','CNY')`
	if _, err := pool.Exec(ctx, insert); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, insert); err == nil {
		t.Fatal("expected PRIMARY KEY(tenant_id,event_id) to dedupe client retries")
	}
}

func TestETLJobLayerConstraint(t *testing.T) {
	pool := setupLayering(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO etl_jobs (id,name,layer,schedule) VALUES ('j1','dws 日聚合','dws','0 2 * * *')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO etl_jobs (id,name,layer,schedule) VALUES ('j2','非法层','odsx','0 2 * * *')`); err == nil {
		t.Fatal("expected layer CHECK to reject unknown layer")
	}
}

func TestDWSLongTableHoldsMultipleMetrics(t *testing.T) {
	pool := setupLayering(t)
	ctx := context.Background()
	for _, metric := range []string{"deposit_amount", "ggr", "valid_turnover"} {
		if _, err := pool.Exec(ctx, `INSERT INTO report_dws_daily
			(tenant_id,day,currency,dimension,dimension_id,metric_code,value)
			VALUES ('t1', DATE '2026-12-01','CNY','tenant','t1',$1,100)`, metric); err != nil {
			t.Fatalf("metric %s: %v", metric, err)
		}
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM report_dws_daily WHERE tenant_id='t1' AND day=DATE '2026-12-01'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("rows=%d want 3", n)
	}
}
