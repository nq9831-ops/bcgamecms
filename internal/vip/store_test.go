package vip

import (
	"context"
	"os"
	"testing"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5/pgxpool"
)

const vipDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=vip"
const vipLedgerDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=public_vip"

func setupVIP(t *testing.T) (*pgxpool.Pool, *ledger.Store, *pgxpool.Pool) {
	t.Helper()
	pool := mustPool(t, os.Getenv("TEST_VIP_DATABASE_URL"), vipDSN)
	ledgerPool := mustPool(t, os.Getenv("TEST_VIP_LEDGER_DATABASE_URL"), vipLedgerDSN)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `DROP SCHEMA IF EXISTS vip CASCADE; CREATE SCHEMA vip;`); err != nil {
		t.Fatalf("reset vip schema: %v", err)
	}
	runMigration(t, pool, "../../db/vip/migrations/001_init.sql")
	if _, err := ledgerPool.Exec(ctx, `DROP SCHEMA IF EXISTS public_vip CASCADE; CREATE SCHEMA public_vip;`); err != nil {
		t.Fatalf("reset public_vip schema: %v", err)
	}
	runMigration(t, ledgerPool, "../../db/ledger/migrations/001_init.sql")
	if _, err := ledgerPool.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1','test','CNY')`); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		ledgerPool.Close()
	})
	return pool, ledger.NewStore(ledgerPool), ledgerPool
}

func mustPool(t *testing.T, env, fallback string) *pgxpool.Pool {
	t.Helper()
	dsn := env
	if dsn == "" {
		dsn = fallback
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatalf("postgres unavailable: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		pool.Close()
		t.Fatalf("postgres unreachable: %v", err)
	}
	return pool
}

func runMigration(t *testing.T, pool *pgxpool.Pool, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read migration %s: %v", path, err)
	}
	if _, err := pool.Exec(context.Background(), string(data)); err != nil {
		t.Fatalf("apply migration %s: %v", path, err)
	}
}

func TestSetupAppliesVIPMigration(t *testing.T) {
	pool, _, _ := setupVIP(t)
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM vip_members`).Scan(&count); err != nil {
		t.Fatalf("query vip_members: %v", err)
	}
}
