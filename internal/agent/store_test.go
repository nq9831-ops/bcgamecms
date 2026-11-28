package agent

import (
	"context"
	"os"
	"testing"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5/pgxpool"
)

const agentDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=agent"
const agentLedgerDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=public_agent"

func setupAgent(t *testing.T) (*pgxpool.Pool, *ledger.Store, *pgxpool.Pool) {
	t.Helper()
	pool := mustPool(t, os.Getenv("TEST_AGENT_DATABASE_URL"), agentDSN)
	ledgerPool := mustPool(t, os.Getenv("TEST_AGENT_LEDGER_DATABASE_URL"), agentLedgerDSN)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `DROP SCHEMA IF EXISTS agent CASCADE; CREATE SCHEMA agent;`); err != nil {
		t.Fatalf("reset agent schema: %v", err)
	}
	runMigration(t, pool, "../../db/agent/migrations/001_init.sql")
	if _, err := ledgerPool.Exec(ctx, `DROP SCHEMA IF EXISTS public_agent CASCADE; CREATE SCHEMA public_agent;`); err != nil {
		t.Fatalf("reset public_agent schema: %v", err)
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

func TestSetupAppliesAgentMigration(t *testing.T) {
	pool, _, _ := setupAgent(t)
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM agents`).Scan(&count); err != nil {
		t.Fatalf("query agents: %v", err)
	}
}
