package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"bcgame/internal/responsible"
)

// Spec §8 cadences: due limit changes apply every 60s, the loss-reminder scan
// runs every 5 minutes. Online-time reminders are written by the heartbeat
// (RecordActivity), so the scheduler only scans losses.
const (
	responsibleLimitInterval    = time.Minute
	responsibleReminderInterval = 5 * time.Minute
)

// responsibleLimitJob applies pending limit changes whose effective_at has
// passed. A failed pass is logged by the runner and never blocks other jobs or
// the next tick; the applier is idempotent, so the next pass retries safely.
type responsibleLimitJob struct {
	svc      *responsible.Service
	interval time.Duration
	logger   *slog.Logger
}

func (j responsibleLimitJob) Name() string            { return "rgApplyLimitChanges" }
func (j responsibleLimitJob) Interval() time.Duration { return j.interval }
func (j responsibleLimitJob) Run(ctx context.Context) error {
	applied, err := j.svc.ApplyDueLimitChanges(ctx)
	logger := j.logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.Info("responsible limit changes applied", "applied", applied)
	if err != nil {
		return fmt.Errorf("responsible limit apply: %w", err)
	}
	return nil
}

// responsibleReminderJob scans the current UTC day's settled net losses and
// writes one loss reminder per user and currency at or over the configured
// threshold. Repeated runs dedupe on the reminder unique key; failures are
// logged by the runner and retried on the next tick.
type responsibleReminderJob struct {
	svc      *responsible.Service
	interval time.Duration
	logger   *slog.Logger
}

func (j responsibleReminderJob) Name() string            { return "rgLossReminderScan" }
func (j responsibleReminderJob) Interval() time.Duration { return j.interval }
func (j responsibleReminderJob) Run(ctx context.Context) error {
	inserted, err := j.svc.ScanReminders(ctx)
	logger := j.logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.Info("responsible loss reminders inserted", "inserted", inserted)
	if err != nil {
		return fmt.Errorf("responsible loss reminder scan: %w", err)
	}
	return nil
}
