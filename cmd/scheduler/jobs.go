package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"bcgame/internal/canada28"
	"bcgame/internal/deposit"
	"bcgame/internal/game"
	"bcgame/internal/gamecatalog"
	"bcgame/internal/ledger"
	"bcgame/internal/notify"
	"bcgame/internal/recon"
	"bcgame/internal/slot"
	"bcgame/internal/tablegame"

	"github.com/jackc/pgx/v5/pgxpool"
)

type operationalJob struct {
	name     string
	interval time.Duration
	run      func(context.Context) error
}

func (j operationalJob) Name() string            { return j.name }
func (j operationalJob) Interval() time.Duration { return j.interval }
func (j operationalJob) Run(ctx context.Context) error {
	return j.run(ctx)
}

type fanoutJob struct {
	fanout   func(context.Context, time.Time) (int, error)
	clock    func() time.Time
	since    time.Time
	interval time.Duration
	logger   *slog.Logger
}

func (j *fanoutJob) Name() string            { return "notifyFanout" }
func (j *fanoutJob) Interval() time.Duration { return j.interval }
func (j *fanoutJob) Run(ctx context.Context) error {
	now := j.clock().UTC()
	added, err := j.fanout(ctx, j.since)
	if err != nil {
		return err
	}
	// Advance to the start of the completed window, not its end, so events
	// committed while a scan is running remain visible to the next scan.
	j.since = now
	if j.logger != nil {
		j.logger.Info("notify fanout completed", "added", added)
	}
	return nil
}

type notifyDispatchJob struct {
	dispatch func(context.Context, int) error
	limit    int
	interval time.Duration
}

func (j notifyDispatchJob) Name() string            { return "notifyDispatch" }
func (j notifyDispatchJob) Interval() time.Duration { return j.interval }
func (j notifyDispatchJob) Run(ctx context.Context) error {
	return j.dispatch(ctx, j.limit)
}

type integrityJob struct {
	tenants  []string
	check    func(context.Context, string, time.Time) (recon.IntegrityReport, error)
	clock    func() time.Time
	interval time.Duration
	logger   *slog.Logger
}

const defaultIntegrityConcurrency = 4

func (j integrityJob) Name() string            { return "integrity" }
func (j integrityJob) Interval() time.Duration { return j.interval }
func (j integrityJob) Run(ctx context.Context) error {
	logger := j.logger
	if logger == nil {
		logger = slog.Default()
	}
	var errs []error
	var errsMu sync.Mutex
	tenantJobs := make(chan string)
	workers := min(defaultIntegrityConcurrency, len(j.tenants))
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for tenant := range tenantJobs {
				if ctx.Err() != nil {
					return
				}
				asOf := time.Now().UTC()
				if j.clock != nil {
					asOf = j.clock().UTC()
				}
				report, err := j.check(ctx, tenant, asOf)
				if err != nil {
					logger.Error("integrity tenant failed", "tenant_id", tenant, "error", err)
					errsMu.Lock()
					errs = append(errs, fmt.Errorf("integrity tenant %s: %w", tenant, err))
					errsMu.Unlock()
					continue
				}
				logger.Info("integrity completed", "tenant_id", tenant, "mismatches", report.Mismatches)
			}
		}()
	}
	for _, tenant := range j.tenants {
		select {
		case tenantJobs <- tenant:
		case <-ctx.Done():
			close(tenantJobs)
			wg.Wait()
			return errors.Join(errs...)
		}
	}
	close(tenantJobs)
	wg.Wait()
	return errors.Join(errs...)
}

func newSchedulerPool(databaseURL string, schemas ...string) (*pgxpool.Pool, error) {
	for _, schema := range schemas {
		if !schemaIdentifier.MatchString(schema) {
			return nil, fmt.Errorf("scheduler: invalid schema identifier")
		}
	}
	poolConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		// Parse errors can contain the complete URL, including credentials.
		return nil, fmt.Errorf("scheduler: invalid database configuration")
	}
	if poolConfig.ConnConfig.RuntimeParams == nil {
		poolConfig.ConnConfig.RuntimeParams = make(map[string]string)
	}
	poolConfig.ConnConfig.RuntimeParams["search_path"] = strings.Join(schemas, ",")
	return pgxpool.NewWithConfig(context.Background(), poolConfig)
}

func newJobs(ctx context.Context, cfg Config, logger *slog.Logger) ([]Job, func(), error) {
	if logger == nil {
		logger = slog.Default()
	}
	var pools []*pgxpool.Pool
	var slotService *slot.Service
	var canada28Service *canada28.Service
	closePools := func() {
		if slotService != nil {
			slotService.Close()
		}
		// The advisory-lock pool is a separate connection pool, so it must be
		// released before the shared pools it was derived from.
		if canada28Service != nil {
			canada28Service.Close()
		}
		for _, pool := range pools {
			pool.Close()
		}
	}
	newPool := func(schemas ...string) (*pgxpool.Pool, error) {
		pool, err := newSchedulerPool(cfg.DatabaseURL, schemas...)
		if err != nil {
			closePools()
			return nil, err
		}
		pools = append(pools, pool)
		return pool, nil
	}
	ledgerPool, err := newPool(cfg.Schemas.Ledger)
	if err != nil {
		return nil, nil, err
	}
	depositPool, err := newPool(cfg.Schemas.Deposit)
	if err != nil {
		return nil, nil, err
	}
	withdrawPool, err := newPool(cfg.Schemas.Withdraw)
	if err != nil {
		return nil, nil, err
	}
	gamePool, err := newPool(cfg.Schemas.Game)
	if err != nil {
		return nil, nil, err
	}
	notifyPool, err := newPool(cfg.Schemas.Notify)
	if err != nil {
		return nil, nil, err
	}
	reconPool, err := newPool(cfg.Schemas.Recon, cfg.Schemas.Deposit, cfg.Schemas.Withdraw, cfg.Schemas.Game, cfg.Schemas.Ledger)
	if err != nil {
		return nil, nil, err
	}

	ledgerStore := ledger.NewStore(ledgerPool)
	depositStore := deposit.NewStore(depositPool)
	catalogStore, err := gamecatalog.NewStore(gamePool, gamecatalog.Config{Schema: cfg.Schemas.Game})
	if err != nil {
		closePools()
		return nil, nil, err
	}
	gameStore := game.NewStore(gamePool, catalogStore)
	tableGameStore := tablegame.NewStore(gamePool)
	slotService = slot.NewService(gamePool, gameStore, ledgerStore)
	canada28Service = canada28.NewService(gamePool, gameStore, ledgerStore)
	dispatcher := notify.NewDispatcher(notifyPool, map[notify.Channel]notify.Sender{
		notify.ChannelInApp: notify.NewInAppSender(notifyPool),
	})
	fanout := notify.NewFanout(notify.FanoutPools{
		Deposit: depositPool, Withdraw: withdrawPool, Game: gamePool, Notify: notifyPool,
	}, time.Now)
	reconStore := recon.NewStore(reconPool, depositStore)

	fanoutJob := &fanoutJob{
		fanout: fanout.Run,
		clock:  time.Now,
		since:  time.Now().UTC().Add(-10 * time.Minute),
		logger: logger,
	}
	fanoutJob.interval = cfg.Intervals.NotifyFanout
	integrity := integrityJob{
		tenants:  cfg.Tenants,
		check:    reconStore.CheckIntegrity,
		interval: cfg.Intervals.Integrity,
		logger:   logger,
	}
	jobs := []Job{
		operationalJob{
			name: "depositRetry", interval: cfg.Intervals.DepositRetry,
			run: func(ctx context.Context) error {
				scanned, credited, err := depositStore.RetryUncredited(ctx, ledgerStore, 100)
				if err != nil {
					return err
				}
				logger.Info("deposit retry completed", "scanned", scanned, "credited", credited)
				return nil
			},
		},
		operationalJob{
			name: "settlementSweep", interval: cfg.Intervals.SettlementSweep,
			run: func(ctx context.Context) error {
				stats, err := gameStore.SweepUnfinishedSettlements(ctx, ledgerStore, 100)
				if err != nil {
					return err
				}
				logger.Info("settlement sweep completed", "scanned", stats.Scanned, "finalized", stats.Finalized, "errors", stats.Errors)
				return nil
			},
		},
		operationalJob{
			name: "betRecovery", interval: cfg.Intervals.BetRecovery,
			run: func(ctx context.Context) error {
				stats, err := tableGameStore.RecoverOrphanedBets(ctx, ledgerStore, 100)
				if err != nil {
					return err
				}
				logger.Info("bet recovery completed", "scanned", stats.Scanned, "recovered", stats.Recovered, "errors", stats.Errors)
				return nil
			},
		},
		operationalJob{
			name: "roundRecovery", interval: cfg.Intervals.BetRecovery,
			run: func(ctx context.Context) error {
				recovered, err := tableGameStore.RecoverInterruptedRounds(ctx, ledgerStore, 100)
				if err != nil {
					return err
				}
				logger.Info("round recovery completed", "recovered", recovered)
				return nil
			},
		},
		operationalJob{
			name: "slotRecovery", interval: cfg.Intervals.SlotRecovery,
			run: func(ctx context.Context) error {
				recovered, err := slotService.RecoverPendingSpins(ctx, 100)
				if err != nil {
					return err
				}
				logger.Info("slot recovery completed", "recovered", recovered)
				return nil
			},
		},
		operationalJob{
			name: "roundAdvance", interval: cfg.Intervals.RoundAdvance,
			run: func(ctx context.Context) error {
				var errs []error
				for _, tenant := range cfg.Tenants {
					stats, err := canada28Service.AdvanceDuePeriods(ctx, tenant, 100)
					// Single-period failures arrive as a joined error while the
					// remaining periods still progressed, so the pass is reported
					// before the error is surfaced.
					logger.Info("round advance completed", "tenant_id", tenant,
						"scanned", stats.Scanned, "closed", stats.Closed, "revealed", stats.Revealed,
						"settled", stats.Settled, "skipped", stats.Skipped, "failed", stats.Failed,
						"payout_minor", stats.PayoutMinor)
					if err != nil {
						errs = append(errs, fmt.Errorf("round advance tenant %s: %w", tenant, err))
					}
				}
				return errors.Join(errs...)
			},
		},
		notifyDispatchJob{
			dispatch: dispatcher.DispatchPendingContext,
			limit:    100,
			interval: cfg.Intervals.NotifyDispatch,
		},
		fanoutJob,
		integrity,
	}
	httpClient := newSchedulerHTTPClient(cfg.Services.AdminToken)
	if cfg.Services.DepositURL != "" {
		jobs = append(jobs, depositSweepJob{client: httpClient, endpoint: cfg.Services.DepositURL, interval: cfg.Intervals.DepositSweep, logger: logger})
	} else {
		logger.Warn("scheduler job disabled", "job", "depositSweep", "reason", "SCHEDULER_DEPOSIT_URL is not configured")
	}
	if cfg.Services.WithdrawURL != "" {
		jobs = append(jobs, payoutPollJob{client: httpClient, endpoint: cfg.Services.WithdrawURL, tenants: cfg.Tenants, limit: payoutPollDefaultLimit, interval: cfg.Intervals.PayoutPoll, logger: logger})
	} else {
		logger.Warn("scheduler job disabled", "job", "payoutPoll", "reason", "SCHEDULER_WITHDRAW_URL is not configured")
	}
	if cfg.Services.AuthURL != "" {
		jobs = append(jobs,
			kycHTTPJob{name: "kycExpiry", client: httpClient, endpoint: cfg.Services.AuthURL + "/internal/kyc/expire", interval: cfg.Intervals.KYCExpiry, logger: logger},
			kycHTTPJob{name: "kycGC", client: httpClient, endpoint: cfg.Services.AuthURL + "/internal/kyc/gc", interval: cfg.Intervals.KYCGC, logger: logger},
		)
	} else {
		logger.Warn("scheduler job disabled", "job", "kycExpiry", "reason", "SCHEDULER_AUTH_URL is not configured")
		logger.Warn("scheduler job disabled", "job", "kycGC", "reason", "SCHEDULER_AUTH_URL is not configured")
	}
	if len(cfg.HTTPJobs) > 0 {
		// Generic URLs are operator-configured and must not receive the internal
		// service administrator credential used by deposit/withdraw/auth calls.
		jobs = append(jobs, newHTTPJobsJob(cfg.HTTPJobs, newSchedulerHTTPClient(""), logger))
	}
	return jobs, closePools, nil
}
