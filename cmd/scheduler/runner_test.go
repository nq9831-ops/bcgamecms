package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type fakeJob struct {
	name     string
	run      func(context.Context) error
	interval time.Duration
	call     atomic.Int32
}

func (j *fakeJob) Name() string {
	if j.name != "" {
		return j.name
	}
	return "fake"
}

func (j *fakeJob) Interval() time.Duration {
	if j.interval > 0 {
		return j.interval
	}
	return time.Millisecond
}

func (j *fakeJob) Run(ctx context.Context) error {
	j.call.Add(1)
	return j.run(ctx)
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestRunnerRunsJobImmediatelyBeforeFirstTick(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	job := &fakeJob{
		interval: time.Hour,
		run: func(context.Context) error {
			cancel()
			return nil
		},
	}
	if err := Run(ctx, []Job{job}, discardLogger()); err != nil {
		t.Fatal(err)
	}
	if got := job.call.Load(); got != 1 {
		t.Fatalf("startup calls = %d, want 1", got)
	}
}

func TestRunnerSerialAndRecoversPanic(t *testing.T) {
	job := &fakeJob{run: func(context.Context) error { panic("boom") }}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := Run(ctx, []Job{job}, discardLogger()); err != nil {
		t.Fatal(err)
	}
	if job.call.Load() < 2 {
		t.Fatalf("job calls = %d, want repeated runs after panic", job.call.Load())
	}
}

func TestRunnerDoesNotOverlapAndWaitsForActiveRun(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	job := &fakeJob{run: func(ctx context.Context) error {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, []Job{job}, discardLogger()) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("job did not start")
	}

	// A second goroutine calling the same Run would overlap; Run itself must keep
	// scheduling serial while the first invocation is blocked.
	time.Sleep(20 * time.Millisecond)
	if got := job.call.Load(); got != 1 {
		t.Fatalf("overlapping calls = %d", got)
	}
	cancel()
	select {
	case err := <-done:
		t.Fatalf("Run returned before active job finished: %v", err)
	default:
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not return after active job finished")
	}
}

func TestRunnerStopsNewRunsOnCancellation(t *testing.T) {
	job := &fakeJob{run: func(context.Context) error { return nil }}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, []Job{job}, discardLogger()) }()
	for job.call.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	calls := job.call.Load()
	time.Sleep(5 * time.Millisecond)
	if job.call.Load() != calls {
		t.Fatal("job ran after cancellation")
	}
}

func TestRunnerRealPostgreSQLSlowJobDoesNotStarveOtherJobs(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool, err := pgxpool.New(ctx, "postgres://postgres@127.0.0.1:54329/bcgame_test_game?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("postgres unreachable: %v", err)
	}

	slowStarted := make(chan struct{})
	fastCompleted := make(chan struct{})
	slow := &fakeJob{name: "slow-postgres", run: func(runCtx context.Context) error {
		close(slowStarted)
		_, err := pool.Exec(runCtx, `SELECT pg_sleep(30)`)
		return err
	}}
	fast := &fakeJob{name: "fast-postgres", run: func(runCtx context.Context) error {
		close(fastCompleted)
		<-runCtx.Done()
		return nil
	}}
	done := make(chan error, 1)
	go func() { done <- Run(ctx, []Job{slow, fast}, discardLogger()) }()

	select {
	case <-slowStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("slow PostgreSQL job did not start")
	}
	select {
	case <-fastCompleted:
	case <-time.After(2 * time.Second):
		t.Fatal("slow PostgreSQL job starved the independent fast job")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runner did not stop after canceling the PostgreSQL job")
	}
}

func TestRunnerContinuesAfterJobErrors(t *testing.T) {
	job := &fakeJob{run: func(context.Context) error { return errors.New("temporary failure") }}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := Run(ctx, []Job{job}, discardLogger()); err != nil {
		t.Fatalf("Run returned job error: %v", err)
	}
	if job.call.Load() < 2 {
		t.Fatal("job was not retried after error")
	}
}
