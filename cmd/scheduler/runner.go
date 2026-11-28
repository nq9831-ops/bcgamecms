package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

// Job is one independently scheduled operational unit. Implementations must
// also provide Interval; Run never starts a second invocation concurrently.
type Job interface {
	Name() string
	Run(context.Context) error
}

type intervalJob interface {
	Interval() time.Duration
}

const defaultJobInterval = time.Minute

// Run schedules each job on its own serial ticker until ctx is canceled, then
// waits for all active invocations to return. Panics are isolated to one run.
func Run(ctx context.Context, jobs []Job, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.Default()
	}
	done := make(chan struct{}, len(jobs))
	for _, job := range jobs {
		go func(job Job) {
			defer func() { done <- struct{}{} }()
			interval := defaultJobInterval
			if scheduled, ok := job.(intervalJob); ok {
				interval = scheduled.Interval()
			}
			if interval <= 0 {
				logger.Error("invalid job interval", "job", job.Name())
				return
			}
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				if ctx.Err() != nil {
					return
				}
				runJob(ctx, job, logger)
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		}(job)
	}
	for range jobs {
		<-done
	}
	return nil
}

func runJob(ctx context.Context, job Job, logger *slog.Logger) {
	started := time.Now()
	defer func() {
		if recovered := recover(); recovered != nil {
			logger.Error("job panic recovered", "job", job.Name(), "panic_type", fmt.Sprintf("%T", recovered), "duration", time.Since(started))
		}
	}()
	if err := job.Run(ctx); err != nil {
		logger.Error("job failed", "job", job.Name(), "error", err, "duration", time.Since(started))
		return
	}
	logger.Info("job completed", "job", job.Name(), "duration", time.Since(started))
}
