package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"bcgame/internal/approval"
	"bcgame/internal/export"
)

// The W0 shared contracts ship two database sweeps that must be driven by the
// scheduler: approvals whose SLA elapsed, and export jobs left approved but
// never rendered. Both are idempotent, so a failed tick is retried safely on the
// next pass and never blocks other jobs.
const (
	approvalEscalateInterval = 30 * time.Second
	exportExpireInterval     = 5 * time.Minute
)

// approvalEscalateJob drives approval.Store.EscalateDue: timed-out approvals
// move to the timeout state with an audit event and a best-effort notification.
type approvalEscalateJob struct {
	store    *approval.Store
	interval time.Duration
	logger   *slog.Logger
}

func (j approvalEscalateJob) Name() string            { return "approvalEscalate" }
func (j approvalEscalateJob) Interval() time.Duration { return j.interval }
func (j approvalEscalateJob) Run(ctx context.Context) error {
	escalated, err := j.store.EscalateDue(ctx)
	logger := j.logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.Info("approval escalations swept", "escalated", escalated)
	if err != nil {
		return fmt.Errorf("approval escalate: %w", err)
	}
	return nil
}

// exportExpireJob drives export.Store.ExpireStale: approved/rendering jobs with
// no file past their TTL move to the expired state, closing the last open door
// in the export lifecycle.
type exportExpireJob struct {
	store    *export.Store
	interval time.Duration
	logger   *slog.Logger
}

func (j exportExpireJob) Name() string            { return "exportExpire" }
func (j exportExpireJob) Interval() time.Duration { return j.interval }
func (j exportExpireJob) Run(ctx context.Context) error {
	expired, err := j.store.ExpireStale(ctx, time.Now().UTC())
	logger := j.logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.Info("stale exports expired", "expired", expired)
	if err != nil {
		return fmt.Errorf("export expire: %w", err)
	}
	return nil
}
