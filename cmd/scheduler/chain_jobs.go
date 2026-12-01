package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"bcgame/internal/deposit"
)

// chainScanJob records USDT transfers that land on bound collection addresses.
// It writes chain facts only: crediting stays on the deposit service's existing
// SweepOpenDeposits → ProcessCallback path, so this job never moves money.
//
// One pass per configured tenant, each bounded by maxBlocks. A failing tenant is
// logged and joined into the returned error; the runner records it and the next
// tick retries, so a node outage never blocks the other tenants or other jobs.
type chainScanJob struct {
	store     *deposit.Store
	tenants   []string
	chain     string
	source    deposit.ChainSource
	contract  string
	maxBlocks int
	interval  time.Duration
	logger    *slog.Logger
}

func (j chainScanJob) Name() string            { return "chainScan" }
func (j chainScanJob) Interval() time.Duration { return j.interval }
func (j chainScanJob) Run(ctx context.Context) error {
	logger := j.logger
	if logger == nil {
		logger = slog.Default()
	}
	var errs []error
	for _, tenant := range j.tenants {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			break
		}
		stats, err := j.store.ScanChain(ctx, tenant, j.chain, j.source, j.contract, j.maxBlocks)
		logger.Info("chain scan completed", "tenant_id", tenant, "chain", j.chain,
			"scanned", stats.Scanned, "recorded", stats.Recorded, "skipped", stats.Skipped,
			"reorgs", stats.Reorgs, "errors", stats.Errors)
		if err != nil {
			logger.Error("chain scan failed", "tenant_id", tenant, "chain", j.chain, "error", err)
			errs = append(errs, fmt.Errorf("chain scan tenant %s: %w", tenant, err))
			continue
		}
		// ScanChain reports block/transfer failures in the stats and stops without
		// advancing the cursor. Surface them as a failed pass so the runner logs
		// the tenant; the next tick retries from the same cursor.
		if stats.Errors > 0 {
			errs = append(errs, fmt.Errorf("chain scan tenant %s: %d block or transfer errors", tenant, stats.Errors))
			continue
		}
		// A clean pass is the scanner's readiness proof for the gateway's
		// address-issuance gate. A heartbeat write failure fails the pass so the
		// operator sees it and the gate goes stale instead of lying.
		detail := fmt.Sprintf("scanned=%d recorded=%d skipped=%d reorgs=%d",
			stats.Scanned, stats.Recorded, stats.Skipped, stats.Reorgs)
		if err := j.store.RecordChainHeartbeat(ctx, tenant, deposit.HeartbeatScan, time.Now().UTC(), detail); err != nil {
			logger.Error("chain scan heartbeat failed", "tenant_id", tenant, "chain", j.chain, "error", err)
			errs = append(errs, fmt.Errorf("chain scan heartbeat tenant %s: %w", tenant, err))
		}
	}
	return errors.Join(errs...)
}

// newChainScanJob builds the scanner from configuration. An empty node URL
// disables the job (nil, nil), matching the other optional operational jobs; a
// configured but invalid endpoint or contract fails startup instead of silently
// collecting nothing. The API key is never logged.
func newChainScanJob(cfg Config, store *deposit.Store, logger *slog.Logger) (Job, error) {
	if strings.TrimSpace(cfg.Chain.NodeURL) == "" {
		return nil, nil
	}
	if _, err := deposit.TronHexToBase58(cfg.Chain.Contract); err != nil {
		return nil, fmt.Errorf("scheduler: invalid USDT contract: %w", err)
	}
	source, err := deposit.NewNodeSource(deposit.NodeSourceConfig{
		BaseURL: cfg.Chain.NodeURL, APIKey: cfg.Chain.APIKey, Timeout: cfg.Chain.Timeout,
	})
	if err != nil {
		return nil, fmt.Errorf("scheduler: chain node source: %w", err)
	}
	tenants := cfg.Chain.targetTenants
	if tenants == nil {
		// Direct construction is used by scanner tests. Production LoadConfig
		// rejects a node with no shared registration before job assembly.
		tenants = cfg.Tenants
	}
	return chainScanJob{
		store: store, tenants: tenants, chain: deposit.ChainTRC20, source: source,
		contract: cfg.Chain.Contract, maxBlocks: cfg.Chain.MaxBlocks,
		interval: cfg.Intervals.ChainScan, logger: logger,
	}, nil
}
