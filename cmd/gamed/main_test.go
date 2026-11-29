package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"bcgame/internal/game"
	"bcgame/internal/gamecatalog"
	"bcgame/internal/ledger"
	"bcgame/internal/plugin"

	"github.com/jackc/pgx/v5/pgxpool"
)

const gamedDatabaseURL = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"

func pluginRegistryForTest() *plugin.Registry {
	registry := plugin.NewRegistry()
	if err := registry.RegisterNative(plugin.NewDiceNative()); err != nil {
		panic(err)
	}
	return registry
}

func setupGamed(t *testing.T) (*pgxpool.Pool, *pgxpool.Pool) {
	t.Helper()
	gamePool, err := newPoolWithSchema(context.Background(), gamedDatabaseURL, "gamed_game")
	if err != nil {
		t.Fatalf("connect game schema: %v", err)
	}
	ledgerPool, err := newPoolWithSchema(context.Background(), gamedDatabaseURL, "gamed_ledger")
	if err != nil {
		gamePool.Close()
		t.Fatalf("connect ledger schema: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := gamePool.Exec(ctx, `DROP SCHEMA IF EXISTS gamed_game CASCADE`); err != nil {
			t.Errorf("clean game schema: %v", err)
		}
		if _, err := ledgerPool.Exec(ctx, `DROP SCHEMA IF EXISTS gamed_ledger CASCADE`); err != nil {
			t.Errorf("clean ledger schema: %v", err)
		}
		gamePool.Close()
		ledgerPool.Close()
	})

	ctx := context.Background()
	if _, err := gamePool.Exec(ctx, `DROP SCHEMA IF EXISTS gamed_game CASCADE; CREATE SCHEMA gamed_game;`); err != nil {
		t.Fatalf("reset game schema: %v", err)
	}
	for _, name := range []string{"001_init.sql", "002_settlements.sql", "003_tables.sql", "004_active_round_unique.sql", "007_game_catalog.sql", "012_normalize_sicbo_game_id.sql"} {
		runGamedMigration(t, gamePool, "../../db/game/migrations/"+name)
	}
	if _, err := ledgerPool.Exec(ctx, `DROP SCHEMA IF EXISTS gamed_ledger CASCADE; CREATE SCHEMA gamed_ledger;`); err != nil {
		t.Fatalf("reset ledger schema: %v", err)
	}
	runGamedMigration(t, ledgerPool, "../../db/ledger/migrations/001_init.sql")
	if _, err := ledgerPool.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1','test','CNY')`); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	return gamePool, ledgerPool
}

func runGamedMigration(t *testing.T, pool *pgxpool.Pool, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read migration %s: %v", path, err)
	}
	if _, err := pool.Exec(context.Background(), string(data)); err != nil {
		t.Fatalf("apply migration %s: %v", path, err)
	}
}

func TestGamedStepCreatesAndOpensRound(t *testing.T) {
	gamePool, ledgerPool := setupGamed(t)
	ctx := context.Background()
	if _, err := gamePool.Exec(ctx, `
		INSERT INTO game_tables (id, tenant_id, game_id, currency, min_bet_minor, max_bet_minor, status, odds_config)
		VALUES ('table-1', 't1', 'dice.sicbo', 'CNY', 100, 5000, 1, '{}'::jsonb)`); err != nil {
		t.Fatalf("seed table: %v", err)
	}
	cfg, err := loadConfig(func(key string) string {
		if key == "SERVICE_CONFIG" {
			return validGamedConfig
		}
		return ""
	})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	catalog, err := gamecatalog.NewStore(gamePool, gamecatalog.Config{Schema: "gamed_game"})
	if err != nil {
		t.Fatal(err)
	}
	orchestrator, err := buildOrchestrator(cfg, game.NewStore(gamePool, catalog), ledger.NewStore(ledgerPool), pluginRegistryForTest(), func() time.Time { return now })
	if err != nil {
		t.Fatalf("build orchestrator: %v", err)
	}
	if orchestrator.Evaluate == nil {
		t.Fatal("build orchestrator must wire the native evaluator")
	}
	win, payout, err := orchestrator.Evaluate("dice.sicbo", "big", "4,3,4", 1000)
	if err != nil || !win || payout != 2000 {
		t.Fatalf("orchestrator evaluator = %v %d %v", win, payout, err)
	}
	if err := orchestrator.Step(ctx, cfg.TenantID); err != nil {
		t.Fatalf("step: %v", err)
	}
	round, err := orchestrator.Store.CurrentRound(ctx, cfg.TenantID, "table-1")
	if err != nil {
		t.Fatalf("current round: %v", err)
	}
	if round.Status != game.RoundStatusOpen || round.RoundNo != 20261129120000 ||
		!round.LockAt.Equal(now.Add(20*time.Second)) || round.DrawAt == nil || !round.DrawAt.Equal(now.Add(30*time.Second)) {
		t.Fatalf("round = %+v", round)
	}
	var count int
	if err := gamePool.QueryRow(ctx, `SELECT count(*) FROM rounds`).Scan(&count); err != nil {
		t.Fatalf("count rounds: %v", err)
	}
	if count != 1 {
		t.Fatalf("round count = %d, want 1", count)
	}
}

func TestRunStopsWhenContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := run(ctx, nil, time.Hour, "t1", logger); err != nil {
		t.Fatalf("run canceled context: %v", err)
	}
}

func TestRunStopsAfterActiveStepWhenCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	orchestrator := &game.Orchestrator{
		Store: game.NewStore(nil, nil),
		Now: func() time.Time {
			cancel()
			return time.Now()
		},
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := run(ctx, orchestrator, time.Hour, "t1", logger); err != nil {
		t.Fatalf("run active step: %v", err)
	}
}

func TestStepSafelyRecoversPanic(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := stepSafely(context.Background(), nil, "t1", logger); err == nil {
		t.Fatal("nil orchestrator panic must be returned as an error")
	}
}
