// Command gamed advances scheduled game rounds until SIGTERM or interrupt.
package main

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"bcgame/internal/game"
	"bcgame/internal/gamecatalog"
	"bcgame/internal/ledger"
	"bcgame/internal/plugin"

	"github.com/jackc/pgx/v5/pgxpool"
)

func newPoolWithSchema(ctx context.Context, dsn, schema string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("gamed: parse database config: %w", err)
	}
	if cfg.ConnConfig.Config.RuntimeParams == nil {
		cfg.ConnConfig.Config.RuntimeParams = make(map[string]string)
	}
	cfg.ConnConfig.Config.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("gamed: connect database: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("gamed: ping database: %w", err)
	}
	return pool, nil
}

func buildOrchestrator(cfg config, gameStore *game.Store, ledgerStore *ledger.Store, registry *plugin.Registry, now func() time.Time) (*game.Orchestrator, error) {
	if registry == nil {
		return nil, fmt.Errorf("gamed: plugin registry is required")
	}
	schedules := make([]game.TableSchedule, 0, len(cfg.Tables))
	drawers := make(map[string]plugin.Native, len(cfg.Tables))
	evaluators := make(map[string]plugin.NativeEvaluator, len(cfg.Tables))
	for _, table := range cfg.Tables {
		native, ok := registry.GetNative(table.GameID)
		if !ok {
			return nil, fmt.Errorf("gamed: no native plugin for game %q", table.GameID)
		}
		evaluator, ok := registry.GetNativeEvaluator(table.GameID)
		if !ok {
			return nil, fmt.Errorf("gamed: native plugin %q has no bet evaluator", table.GameID)
		}
		drawers[table.ID] = native
		evaluators[table.GameID] = evaluator
		schedules = append(schedules, game.TableSchedule{
			TableID:       table.ID,
			GameID:        table.GameID,
			RoundInterval: time.Duration(table.RoundInterval),
			BettingWindow: time.Duration(table.BettingWindow),
		})
	}
	if gameStore == nil || ledgerStore == nil {
		return nil, fmt.Errorf("gamed: game and ledger stores are required")
	}
	gameStore = gameStore.WithBetValidators(registry.NativeBetValidators())
	if now == nil {
		now = time.Now
	}
	return &game.Orchestrator{
		Store:     gameStore,
		Ledger:    ledgerStore,
		Now:       now,
		Schedules: schedules,
		Draw: func(tableID, roundID string) (string, map[string]string, error) {
			native, ok := drawers[tableID]
			if !ok {
				return "", nil, fmt.Errorf("gamed: no schedule for table %q", tableID)
			}
			return native.Draw(roundID)
		},
		Evaluate: func(gameID, selection, resultCode string, stake int64) (bool, int64, error) {
			evaluator, ok := evaluators[gameID]
			if !ok {
				return false, 0, fmt.Errorf("gamed: no evaluator for game %q", gameID)
			}
			return evaluator.EvaluateBet(selection, resultCode, stake)
		},
	}, nil
}

func run(ctx context.Context, orchestrator *game.Orchestrator, tick time.Duration, tenantID string, logger *slog.Logger) error {
	if ctx.Err() != nil {
		return nil
	}
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		if err := stepSafely(ctx, orchestrator, tenantID, logger); err != nil {
			logger.Error("gamed: step failed", "err", err)
		}
		select {
		case <-ctx.Done():
			logger.Info("gamed: shutting down")
			return nil
		case <-ticker.C:
		}
	}
}

func stepSafely(ctx context.Context, orchestrator *game.Orchestrator, tenantID string, logger *slog.Logger) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("gamed: step panic: %v", recovered)
			logger.Error("gamed: recovered panic", "err", err)
		}
	}()
	return orchestrator.Step(ctx, tenantID)
}

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	gamePool, err := newPoolWithSchema(ctx, cfg.DatabaseURL, cfg.Schemas.Game)
	if err != nil {
		log.Fatal(err)
	}
	defer gamePool.Close()
	ledgerPool, err := newPoolWithSchema(ctx, cfg.DatabaseURL, cfg.Schemas.Ledger)
	if err != nil {
		log.Fatal(err)
	}
	defer ledgerPool.Close()

	registry := plugin.NewRegistry()
	if err := registry.RegisterNative(plugin.NewDiceNative()); err != nil {
		log.Fatal(err)
	}
	catalogStore, err := gamecatalog.NewStore(gamePool, gamecatalog.Config{Schema: cfg.Schemas.Game})
	if err != nil {
		log.Fatal(err)
	}
	orchestrator, err := buildOrchestrator(cfg, game.NewStore(gamePool, catalogStore), ledger.NewStore(ledgerPool), registry, time.Now)
	if err != nil {
		log.Fatal(err)
	}
	logger.Info("gamed: started", "tenant_id", cfg.TenantID, "tables", len(cfg.Tables), "tick", time.Duration(cfg.Tick))
	if err := run(ctx, orchestrator, time.Duration(cfg.Tick), cfg.TenantID, logger); err != nil {
		log.Fatal(err)
	}
}
