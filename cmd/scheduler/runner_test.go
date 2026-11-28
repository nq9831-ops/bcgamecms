package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"
)

type fakeJob struct {
	name string
	run  func(context.Context) error
	call atomic.Int32
}

func (j *fakeJob) Name() string {
	if j.name != "" {
		return j.name
	}
	return "fake"
}

func (j *fakeJob) Interval() time.Duration { return time.Millisecond }

func (j *fakeJob) Run(ctx context.Context) error {
	j.call.Add(1)
	return j.run(ctx)
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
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
