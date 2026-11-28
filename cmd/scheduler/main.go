package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := runScheduler(os.Getenv, os.Args[1:], logger); err != nil {
		logger.Error("scheduler stopped", "error", err)
		os.Exit(1)
	}
}

func runScheduler(getenv func(string) string, args []string, logger *slog.Logger) error {
	cfg, err := LoadConfig(getenv, args)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	jobs, closePools, err := newJobs(ctx, cfg, logger)
	if err != nil {
		return err
	}
	defer closePools()
	logger.Info("scheduler started", "jobs", len(jobs), "tenants", len(cfg.Tenants))
	if err := Run(ctx, jobs, logger); err != nil {
		return fmt.Errorf("scheduler run: %w", err)
	}
	logger.Info("scheduler stopped")
	return nil
}
