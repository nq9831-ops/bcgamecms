package responsible

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// defaultTestDSN is the shared integration database. Tests must never skip when
// it is unreachable: a missing database is a broken environment, not a pass.
const defaultTestDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"

// testEnvSeq makes schema names unique per test run, even when two runs overlap
// in the same database and process.
var testEnvSeq atomic.Int64

// testEnv carries the per-test schema names next to their pools so later
// responsible-gambling tasks can address objects in all three schemas.
type testEnv struct {
	pool, gamePool, depositPool       *pgxpool.Pool
	schema, gameSchema, depositSchema string
}

// newTestEnv builds isolated responsible/game/deposit schemas, applies the
// migrations under test and returns the three pools. Schemas are dropped when
// the test finishes.
func newTestEnv(t *testing.T) (*pgxpool.Pool, *pgxpool.Pool, *pgxpool.Pool) {
	t.Helper()
	env := newTestEnvNamed(t)
	return env.pool, env.gamePool, env.depositPool
}

// newTestEnvNamed is newTestEnv plus the schema names, for tests that need to
// qualify objects explicitly.
func newTestEnvNamed(t *testing.T) *testEnv {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		base = defaultTestDSN
	}
	responsibleSchema := uniqueSchemaName(t)
	gameSchema := responsibleSchema + "_game"
	depositSchema := responsibleSchema + "_deposit"
	pool := mustSchemaPool(t, base, responsibleSchema)
	gamePool := mustSchemaPool(t, base, gameSchema)
	depositPool := mustSchemaPool(t, base, depositSchema)
	t.Cleanup(func() {
		for _, s := range []struct {
			schema string
			pool   *pgxpool.Pool
		}{
			{depositSchema, depositPool}, {gameSchema, gamePool}, {responsibleSchema, pool},
		} {
			_, _ = s.pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+pgx.Identifier{s.schema}.Sanitize()+" CASCADE")
			s.pool.Close()
		}
	})
	runSQLFile(t, pool, "../../db/responsible/migrations/001_init.sql")
	createGameFixture(t, gamePool)
	createDepositFixture(t, depositPool)
	return &testEnv{
		pool: pool, gamePool: gamePool, depositPool: depositPool,
		schema: responsibleSchema, gameSchema: gameSchema, depositSchema: depositSchema,
	}
}

// uniqueSchemaName derives a Postgres-safe identifier from the test name and
// pads it with the process id and a per-run counter.
func uniqueSchemaName(t *testing.T) string {
	var b strings.Builder
	b.WriteString("rg_")
	for _, r := range strings.ToLower(t.Name()) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	// _game / _deposit suffixes must stay under the 63 byte identifier limit.
	name := b.String()
	if len(name) > 40 {
		name = name[:40]
	}
	return fmt.Sprintf("%s_%d_%d", name, os.Getpid(), testEnvSeq.Add(1))
}

// mustSchemaPool opens a pool pinned to schema, creating the schema first.
// Connection or ping failures abort the test: integration coverage is required.
func mustSchemaPool(t *testing.T, base, schema string) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(base)
	if err != nil {
		t.Fatalf("parse test database url %q: %v", base, err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("open pool for schema %s: %v", schema, err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatalf("ping postgres at %q: %v (integration tests require a live database)", base, err)
	}
	if _, err := pool.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS "+pgx.Identifier{schema}.Sanitize()); err != nil {
		pool.Close()
		t.Fatalf("create schema %s: %v", schema, err)
	}
	return pool
}

// runSQLFile executes a migration file as one batch.
func runSQLFile(t *testing.T, pool *pgxpool.Pool, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if _, err := pool.Exec(context.Background(), string(raw)); err != nil {
		t.Fatalf("apply %s: %v", path, err)
	}
}

// createGameFixture builds the minimal game tables referenced by the wager
// facts view and its indexes, then applies the view migration.
func createGameFixture(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	for name, ddl := range gameFixtureDDL {
		if _, err := pool.Exec(ctx, ddl); err != nil {
			t.Fatalf("create game fixture %s: %v", name, err)
		}
	}
	runSQLFile(t, pool, "../../db/game/migrations/016_rg_wager_facts.sql")
}

// createDepositFixture builds the minimal deposit_orders table referenced by
// the responsible-gambling deposit index, then applies its migration.
func createDepositFixture(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	for name, ddl := range depositFixtureDDL {
		if _, err := pool.Exec(ctx, ddl); err != nil {
			t.Fatalf("create deposit fixture %s: %v", name, err)
		}
	}
	runSQLFile(t, pool, "../../db/deposit/migrations/006_rg_indexes.sql")
}

// gameFixtureDDL mirrors the real column set of db/game/migrations: only the
// columns the responsible-gambling view and indexes read are kept, with the
// same types and the local constraints that keep fixtures honest.
var gameFixtureDDL = map[string]string{
	"bets": `CREATE TABLE bets (
  id                 text PRIMARY KEY,
  tenant_id          text NOT NULL,
  user_id            text NOT NULL,
  round_id           text NOT NULL,
  round_kind         smallint NOT NULL DEFAULT 1,
  game_id            text NOT NULL,
  table_id           text NOT NULL,
  currency           text NOT NULL,
  total_stake_minor  bigint NOT NULL CHECK (total_stake_minor > 0),
  total_payout_minor bigint,
  net_win_minor      bigint,
  odds_snapshot      jsonb NOT NULL,
  status             smallint NOT NULL,
  source             smallint NOT NULL DEFAULT 1,
  plugin_version     text NOT NULL DEFAULT 'v1',
  placed_at          timestamptz NOT NULL DEFAULT now(),
  settled_at         timestamptz
)`,
	"aviator_bets": `CREATE TABLE aviator_bets (
  id                     text PRIMARY KEY,
  tenant_id              text NOT NULL,
  user_id                text NOT NULL,
  round_id               text NOT NULL,
  currency               text NOT NULL,
  stake_minor            bigint NOT NULL CHECK (stake_minor > 0),
  idempotency_key        text NOT NULL,
  status                 text NOT NULL CHECK (status IN ('pending', 'placed', 'cashed_out', 'settled', 'voided')),
  cashout_multiplier_bps bigint CHECK (cashout_multiplier_bps >= 10000),
  payout_minor           bigint NOT NULL DEFAULT 0 CHECK (payout_minor >= 0),
  created_at             timestamptz NOT NULL DEFAULT now(),
  cashed_out_at          timestamptz,
  settled_at             timestamptz,
  UNIQUE (tenant_id, idempotency_key)
)`,
	"racing_bets": `CREATE TABLE racing_bets (
  id              text PRIMARY KEY,
  tenant_id       text NOT NULL,
  user_id         text NOT NULL,
  round_id        text NOT NULL,
  currency        text NOT NULL,
  stake_minor     bigint NOT NULL CHECK (stake_minor > 0),
  idempotency_key text NOT NULL,
  market          text NOT NULL CHECK (market IN ('win', 'place')),
  selection       text NOT NULL,
  odds_bps        bigint NOT NULL CHECK (odds_bps > 0),
  status          text NOT NULL CHECK (status IN ('pending', 'placed', 'settled', 'voided')),
  payout_minor    bigint NOT NULL DEFAULT 0 CHECK (payout_minor >= 0),
  created_at      timestamptz NOT NULL DEFAULT now(),
  settled_at      timestamptz,
  UNIQUE (tenant_id, idempotency_key)
)`,
}

// depositFixtureDDL mirrors deposit_orders in db/deposit/migrations/001_init.sql
// without the payment_channels foreign key.
var depositFixtureDDL = map[string]string{
	"deposit_orders": `CREATE TABLE deposit_orders (
  id               text PRIMARY KEY,
  tenant_id        text NOT NULL,
  user_id          text NOT NULL,
  channel_id       text NOT NULL,
  amount_minor     bigint NOT NULL CHECK (amount_minor > 0),
  fee_minor        bigint NOT NULL DEFAULT 0 CHECK (fee_minor >= 0),
  credited_minor   bigint,
  currency         text NOT NULL,
  status           smallint NOT NULL,
  channel_order_id text,
  pay_url          text,
  idempotency_key  text NOT NULL,
  is_first_deposit boolean NOT NULL DEFAULT false,
  expires_at       timestamptz NOT NULL,
  paid_at          timestamptz,
  credited_at      timestamptz,
  created_at       timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, idempotency_key)
)`,
}
