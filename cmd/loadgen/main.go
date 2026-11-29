package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	cfg, err := parseConfig(args)
	if err != nil {
		fmt.Fprintf(stderr, "loadgen: %v\n", err)
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	generator, err := newLoadGenerator(cfg)
	if err != nil {
		fmt.Fprintf(stderr, "loadgen: %v\n", err)
		return 2
	}

	started := time.Now()
	runErr := generator.Run(ctx)
	elapsed := time.Since(started)
	reportErr := writeReport(stdout, generator.stats.snapshot(cfg.Scenario, elapsed))
	if runErr != nil {
		fmt.Fprintf(stderr, "loadgen: %v\n", runErr)
	}
	if reportErr != nil {
		fmt.Fprintf(stderr, "loadgen: write report: %v\n", reportErr)
		return 1
	}
	if runErr != nil {
		return 1
	}
	return 0
}
