package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"bcgame/internal/approval"
	"bcgame/internal/aviator"
	"bcgame/internal/canada28"
	"bcgame/internal/deposit"
	"bcgame/internal/draw"
	"bcgame/internal/export"
	"bcgame/internal/game"
	"bcgame/internal/gamecatalog"
	"bcgame/internal/gamewallet"
	"bcgame/internal/ledger"
	"bcgame/internal/notify"
	"bcgame/internal/promo"
	"bcgame/internal/racing"
	"bcgame/internal/recon"
	"bcgame/internal/responsible"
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

// gameAdvanceBatchLimit bounds one unattended kernel pass. The kernels clamp it
// again (default 50, maximum 200) so a misconfiguration cannot turn the sweep into
// an unbounded table scan.
const gameAdvanceBatchLimit = 100

// newAviatorService and newRacingService assemble the self-built crash and racing
// kernels on the scheduler's game pool. Both must receive the game catalog: without
// it the betting switch fails closed and PlaceBet refuses every stake, so the
// scheduler owns the same acceptance gate the gateway enforces.
func newAviatorService(gamePool *pgxpool.Pool, ledgerStore *ledger.Store, catalog *gamecatalog.Store) (*aviator.Service, error) {
	drawStore, err := draw.NewStore(gamePool)
	if err != nil {
		return nil, fmt.Errorf("scheduler: aviator draw store: %w", err)
	}
	service, err := aviator.NewService(gamePool, drawStore, gamewallet.NewLedgerWallet(ledgerStore),
		aviator.WithGameCatalog(catalog))
	if err != nil {
		return nil, fmt.Errorf("scheduler: aviator service: %w", err)
	}
	return service, nil
}

func newRacingService(gamePool *pgxpool.Pool, ledgerStore *ledger.Store, catalog *gamecatalog.Store) (*racing.Service, error) {
	service, err := racing.NewService(gamePool, gamewallet.NewLedgerWallet(ledgerStore),
		racing.WithGameCatalog(catalog))
	if err != nil {
		return nil, fmt.Errorf("scheduler: racing service: %w", err)
	}
	return service, nil
}

func newJobs(ctx context.Context, cfg Config, logger *slog.Logger) ([]Job, func(), error) {
	if logger == nil {
		logger = slog.Default()
	}
	if strings.TrimSpace(cfg.Schemas.Promo) == "" {
		cfg.Schemas.Promo = "promo"
	}
	// Configs predating the responsible schema key must keep working.
	if strings.TrimSpace(cfg.Schemas.Responsible) == "" {
		cfg.Schemas.Responsible = "responsible"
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
	promoPool, err := newPool(cfg.Schemas.Promo)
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
	responsiblePool, err := newPool(cfg.Schemas.Responsible)
	if err != nil {
		return nil, nil, err
	}

	ledgerStore := ledger.NewStore(ledgerPool)
	promoStore := promo.NewStore(promoPool)
	depositStore := deposit.NewStoreWithHooks(depositPool, deposit.Hooks{
		Credited: func(ctx context.Context, tenantID, userID, currency, orderID string, creditMinor int64) error {
			_, err := promoStore.EvaluateDeposit(ctx, ledgerStore, tenantID, userID, currency, creditMinor, orderID)
			return err
		},
	})
	catalogStore, err := gamecatalog.NewStore(gamePool, gamecatalog.Config{Schema: cfg.Schemas.Game})
	if err != nil {
		closePools()
		return nil, nil, err
	}
	gameStore := game.NewStoreWithHooks(gamePool, catalogStore, game.Hooks{
		BetSettled: func(ctx context.Context, tenantID, userID, betID, currency string, stakeMinor int64) error {
			_, err := promoStore.AccrueTurnover(ctx, ledgerStore, tenantID, userID, betID, stakeMinor)
			return err
		},
	})
	tableGameStore := tablegame.NewStore(gamePool)
	slotService = slot.NewService(gamePool, gameStore, ledgerStore)
	canada28Service = canada28.NewService(gamePool, gameStore, ledgerStore)
	aviatorService, err := newAviatorService(gamePool, ledgerStore, catalogStore)
	if err != nil {
		closePools()
		return nil, nil, err
	}
	racingService, err := newRacingService(gamePool, ledgerStore, catalogStore)
	if err != nil {
		closePools()
		return nil, nil, err
	}
	dispatcher := notify.NewDispatcher(notifyPool, map[notify.Channel]notify.Sender{
		notify.ChannelInApp: notify.NewInAppSender(notifyPool),
	})
	fanout := notify.NewFanout(notify.FanoutPools{
		Deposit: depositPool, Withdraw: withdrawPool, Game: gamePool, Notify: notifyPool,
	}, time.Now)
	reconStore := recon.NewStore(reconPool, depositStore)

	responsibleCfg, err := responsible.ConfigFromEnv(os.Getenv)
	if err != nil {
		closePools()
		return nil, nil, fmt.Errorf("scheduler: responsible config: %w", err)
	}
	responsibleService, err := responsible.NewService(responsiblePool, gamePool, depositPool, responsibleCfg)
	if err != nil {
		closePools()
		return nil, nil, fmt.Errorf("scheduler: responsible service: %w", err)
	}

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
		operationalJob{
			name: "aviatorRoundAdvance", interval: cfg.Intervals.RoundAdvance,
			run: func(ctx context.Context) error {
				var errs []error
				for _, tenant := range cfg.Tenants {
					stats, err := aviatorService.AdvanceDueRounds(ctx, tenant, gameAdvanceBatchLimit)
					// A single failing round arrives as a joined error while the rest
					// of the batch still progressed, so the pass is logged before the
					// error surfaces.
					logger.Info("aviator round advance completed", "tenant_id", tenant,
						"scanned", stats.Scanned, "closed", stats.Closed, "revealed", stats.Revealed,
						"settled", stats.Settled, "bets_settled", stats.BetsSettled,
						"skipped", stats.Skipped, "failed", stats.Failed, "payout_minor", stats.PayoutMinor)
					if err != nil {
						errs = append(errs, fmt.Errorf("aviator round advance tenant %s: %w", tenant, err))
					}
				}
				return errors.Join(errs...)
			},
		},
		operationalJob{
			name: "racingRoundAdvance", interval: cfg.Intervals.RoundAdvance,
			run: func(ctx context.Context) error {
				var errs []error
				for _, tenant := range cfg.Tenants {
					stats, err := racingService.AdvanceDueRounds(ctx, tenant, gameAdvanceBatchLimit)
					logger.Info("racing round advance completed", "tenant_id", tenant,
						"scanned", stats.Scanned, "closed", stats.Closed, "revealed", stats.Revealed,
						"settled", stats.Settled, "bets_settled", stats.BetsSettled,
						"skipped", stats.Skipped, "failed", stats.Failed, "payout_minor", stats.PayoutMinor)
					if err != nil {
						errs = append(errs, fmt.Errorf("racing round advance tenant %s: %w", tenant, err))
					}
				}
				return errors.Join(errs...)
			},
		},
		// Refund recovery is the crash backstop for voids that committed before their
		// refunds were journalled. The kernel backlog query is not tenant scoped (bet
		// ids are globally unique), so one pass drains every tenant; running it per
		// tenant would only repeat identical work.
		operationalJob{
			name: "aviatorRefundRecovery", interval: cfg.Intervals.BetRecovery,
			run: func(ctx context.Context) error {
				recovered, err := aviatorService.RecoverRefunds(ctx, gameAdvanceBatchLimit)
				logger.Info("aviator refund recovery completed", "recovered", recovered)
				if err != nil {
					return fmt.Errorf("aviator refund recovery: %w", err)
				}
				return nil
			},
		},
		operationalJob{
			name: "racingRefundRecovery", interval: cfg.Intervals.BetRecovery,
			run: func(ctx context.Context) error {
				recovered, err := racingService.RecoverRefunds(ctx, gameAdvanceBatchLimit)
				logger.Info("racing refund recovery completed", "recovered", recovered)
				if err != nil {
					return fmt.Errorf("racing refund recovery: %w", err)
				}
				return nil
			},
		},
		notifyDispatchJob{
			dispatch: dispatcher.DispatchPendingContext,
			limit:    100,
			interval: cfg.Intervals.NotifyDispatch,
		},
		fanoutJob,
		integrity,
		responsibleLimitJob{svc: responsibleService, interval: responsibleLimitInterval, logger: logger},
		responsibleReminderJob{svc: responsibleService, interval: responsibleReminderInterval, logger: logger},
	}
	chainJob, err := newChainScanJob(cfg, depositStore, logger)
	if err != nil {
		closePools()
		return nil, nil, err
	}
	if chainJob != nil {
		jobs = append(jobs, chainJob)
	} else {
		logger.Warn("scheduler job disabled", "job", "chainScan", "reason", "SCHEDULER_CHAIN_NODE_URL is not configured")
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
	// W0 sweeps are opt-in on an Admin schema. The approval/export tables live in
	// db/admin; until that schema is configured and migrated these jobs stay off,
	// matching the existing chainScan/depositSweep fail-soft pattern. This keeps
	// deployments that predate W0 booting cleanly.
	if adminSchema := strings.TrimSpace(cfg.Schemas.Admin); adminSchema != "" {
		if w0Jobs, err := newW0Jobs(newPool, adminSchema, cfg.DatabaseURL, logger); err != nil {
			logger.Warn("scheduler jobs disabled", "job", "approvalEscalate/exportExpire", "reason", err)
		} else {
			jobs = append(jobs, w0Jobs...)
		}
	} else {
		logger.Warn("scheduler jobs disabled", "job", "approvalEscalate/exportExpire", "reason", "SCHEDULER_SCHEMA_ADMIN is not configured")
	}
	// W60-W65 phase-3 jobs (W63 reporting ETL + CS session/ticket sweeps) are
	// likewise opt-in and fail-soft on their owning schemas.
	phase3Jobs, err := newPhase3Jobs(ctx, newPool, cfg, logger)
	if err != nil {
		logger.Warn("scheduler jobs disabled", "job", "phase3", "reason", err)
	} else {
		jobs = append(jobs, phase3Jobs...)
	}
	// phase5-filestore-gc
	jobs = append(jobs, newPhase5GCJobs(ctx, newPool, cfg, logger)...)
	return jobs, closePools, nil
}

// newW0Jobs constructs the approval and export stores on the admin schema and
// returns the two sweep jobs. It checks that the approvals table is present
// before building the export store (whose constructor fails fast on a missing
// table), so an unmigrated schema simply disables the sweeps instead of
// preventing the scheduler from starting.
func newW0Jobs(newPool func(...string) (*pgxpool.Pool, error), adminSchema, databaseURL string, logger *slog.Logger) ([]Job, error) {
	adminPool, err := newPool(adminSchema)
	if err != nil {
		return nil, err
	}
	regclass, err := adminPool.Query(context.Background(),
		`SELECT to_regclass($1)`, adminSchema+".approvals")
	if err != nil {
		return nil, err
	}
	defer func() {
		if rows, ok := regclass.(interface{ Close() }); ok {
			rows.Close()
		}
	}()
	var present bool
	if regclass.Next() {
		var name *string
		if err := regclass.Scan(&name); err != nil {
			return nil, err
		}
		present = name != nil
	}
	if err := regclass.Err(); err != nil {
		return nil, err
	}
	if !present {
		return nil, fmt.Errorf("approvals table not found in schema %q", adminSchema)
	}
	approvalStore, err := approval.NewStore(adminPool, approval.Config{Schema: adminSchema})
	if err != nil {
		return nil, err
	}
	signingKey := os.Getenv("EXPORT_SIGNING_KEY")
	if len(signingKey) < 32 {
		// ExpireStale never mints download tokens, so a deterministic fallback is
		// safe here; token issuance happens in a separate process with a real key.
		signingKey = "export-expire-sweeper-signing-key-fallback"
	}
	exportStore, err := export.NewStore(adminPool, export.Config{
		Schema: adminSchema, ApprovalSchema: adminSchema, SigningKey: []byte(signingKey),
	}, approvalStore)
	if err != nil {
		return nil, err
	}
	return []Job{
		approvalEscalateJob{store: approvalStore, interval: approvalEscalateInterval, logger: logger},
		exportExpireJob{store: exportStore, interval: exportExpireInterval, logger: logger},
	}, nil
}
