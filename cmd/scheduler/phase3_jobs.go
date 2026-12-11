package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"bcgame/internal/report"
	"bcgame/internal/support"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The W60-W65 phase-3 jobs drive background maintenance for the CS and
// reporting domains. Like the W0 sweeps they are opt-in (enabled only when the
// owning schema is configured and its tables exist) and idempotent, so a failed
// tick is retried safely and never blocks other jobs.

const (
	w63ETLInterval     = 15 * time.Minute
	w63QualityInterval = 5 * time.Minute
	csSessionSweep     = 1 * time.Minute
	csTicketSweep      = 5 * time.Minute
	csReassignTimeout  = 10 * time.Minute
)

// schemaReady returns true when every named table exists in the given schema.
func schemaReady(ctx context.Context, pool *pgxpool.Pool, schema string, tables ...string) bool {
	if pool == nil || schema == "" {
		return false
	}
	for _, table := range tables {
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, schema+"."+table).Scan(&exists); err != nil || !exists {
			return false
		}
	}
	return true
}

// newPhase3Jobs builds the W63 ETL/quality jobs and the W60/W61 CS sweeps.
// newPool is the scheduler's shared pool factory (it owns pool lifecycle);
// cfg.Tenants is the authoritative tenant list. Missing schemas or tables
// disable only the affected jobs, never the scheduler itself.
func newPhase3Jobs(
	ctx context.Context,
	newPool func(...string) (*pgxpool.Pool, error),
	cfg Config,
	logger *slog.Logger,
) ([]Job, error) {
	var jobs []Job

	nonEmpty := func(value, fallback string) string {
		if value != "" {
			return value
		}
		return fallback
	}

	// ---- W63: ODS→DWD→DWS→ADS ETL + data-quality checks ------------------
	if reportSchema := cfg.Schemas.Report; reportSchema != "" {
		reportPool, err := newPool(reportSchema)
		if err != nil {
			return nil, err
		}
		if schemaReady(ctx, reportPool, reportSchema, "etl_jobs", "metric_definitions") {
			store, err := report.NewW63Store(reportPool, report.W63Config{
				ReportSchema:   reportSchema,
				DepositSchema:  nonEmpty(cfg.Schemas.Deposit, "deposit"),
				WithdrawSchema: nonEmpty(cfg.Schemas.Withdraw, "withdraw"),
				GameSchema:     nonEmpty(cfg.Schemas.Game, "game"),
				LedgerSchema:   nonEmpty(cfg.Schemas.Ledger, "ledger"),
				SupportSchema:  nonEmpty(cfg.Schemas.Support, "support"),
			})
			if err != nil {
				return nil, err
			}
			layers := []string{"ods", "dwd", "dws", "ads"}
			jobs = append(jobs, operationalJob{
				name: "w63Etl", interval: w63ETLInterval,
				run: func(ctx context.Context) error {
					day := time.Now().UTC().AddDate(0, 0, -1)
					var errs []error
					for _, tenant := range cfg.Tenants {
						_, err := store.RunETL(ctx, report.W63ETLRequest{
							TenantID: tenant, Day: day, Layers: layers,
						})
						if err != nil {
							// A completeness block is expected and non-fatal: it means
							// quality failed and downstream layers were correctly skipped.
							if errors.Is(err, report.ErrW63QualityBlocked) {
								if logger != nil {
									logger.Warn("w63 ETL blocked by quality gate", "tenant", tenant)
								}
								continue
							}
							errs = append(errs, fmt.Errorf("w63 etl tenant %s: %w", tenant, err))
						}
					}
					return errors.Join(errs...)
				},
			})
			jobs = append(jobs, operationalJob{
				name: "w63Quality", interval: w63QualityInterval,
				run: func(ctx context.Context) error {
					day := time.Now().UTC().AddDate(0, 0, -1)
					var errs []error
					for _, tenant := range cfg.Tenants {
						if _, err := store.RunQualityChecks(ctx, report.W63QualityRequest{
							TenantID: tenant, Day: day,
						}); err != nil {
							errs = append(errs, fmt.Errorf("w63 quality tenant %s: %w", tenant, err))
						}
					}
					return errors.Join(errs...)
				},
			})
		} else if logger != nil {
			logger.Warn("scheduler jobs disabled", "job", "w63Etl/w63Quality", "reason", "report schema not migrated")
		}
	} else if logger != nil {
		logger.Warn("scheduler jobs disabled", "job", "w63Etl/w63Quality", "reason", "SCHEDULER_SCHEMA_REPORT not configured")
	}

	// ---- W60/W61: CS session/ticket sweeps (support schema) ---------------
	if supportSchema := cfg.Schemas.Support; supportSchema != "" {
		supportPool, err := newPool(supportSchema)
		if err != nil {
			return nil, err
		}
		if schemaReady(ctx, supportPool, supportSchema, "tickets") {
			store, err := support.NewStore(supportPool, supportSchema)
			if err != nil {
				return nil, err
			}
			jobs = append(jobs,
				operationalJob{name: "csSessionExpire", interval: csSessionSweep, run: func(ctx context.Context) error {
					n, err := store.ExpireQueued(ctx, time.Now().UTC())
					if err == nil && n > 0 && logger != nil {
						logger.Info("cs queued sessions expired", "count", n)
					}
					return err
				}},
				operationalJob{name: "csSessionReassign", interval: csSessionSweep, run: func(ctx context.Context) error {
					n, err := store.ReassignStale(ctx, time.Now().UTC(), csReassignTimeout)
					if err == nil && n > 0 && logger != nil {
						logger.Info("cs stale sessions reassigned", "count", n)
					}
					return err
				}},
			)
		} else if logger != nil {
			logger.Warn("scheduler jobs disabled", "job", "csSessionExpire/csSessionReassign", "reason", "support schema not migrated")
		}

		// W61 ticket maintenance runs on UserService (same support schema).
		if schemaReady(ctx, supportPool, supportSchema, "tickets") {
			userService, err := support.NewUserService(supportPool, supportSchema, support.DefaultConfig())
			if err != nil {
				return nil, err
			}
			jobs = append(jobs,
				operationalJob{name: "csTicketSLA", interval: csTicketSweep, run: func(ctx context.Context) error {
					breaches, err := userService.EscalateSLABreaches(ctx, time.Now().UTC())
					if err == nil && len(breaches) > 0 && logger != nil {
						logger.Info("cs SLA breaches escalated", "count", len(breaches))
					}
					return err
				}},
				operationalJob{name: "csTicketAutoClose", interval: csTicketSweep, run: func(ctx context.Context) error {
					ids, err := userService.AutoClosePending(ctx, time.Now().UTC())
					if err == nil && len(ids) > 0 && logger != nil {
						logger.Info("cs tickets auto-closed", "count", len(ids))
					}
					return err
				}},
				operationalJob{name: "csFAQExpire", interval: csTicketSweep, run: func(ctx context.Context) error {
					n, err := userService.ExpireFAQ(ctx, time.Now().UTC())
					if err == nil && n > 0 && logger != nil {
						logger.Info("cs faq articles expired", "count", n)
					}
					return err
				}},
			)
		}
	} else if logger != nil {
		logger.Warn("scheduler jobs disabled", "job", "csSession*/csTicket*", "reason", "SCHEDULER_SCHEMA_SUPPORT not configured")
	}

	return jobs, nil
}
