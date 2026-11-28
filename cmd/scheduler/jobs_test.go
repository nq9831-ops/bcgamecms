package main

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"bcgame/internal/recon"
)

func TestFanoutJobAdvancesCursorOnlyAfterSuccess(t *testing.T) {
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	clock := start
	job := &fanoutJob{
		clock: func() time.Time { return clock },
		since: start.Add(-10 * time.Minute),
	}
	var windows []time.Time
	job.fanout = func(_ context.Context, since time.Time) (int, error) {
		windows = append(windows, since)
		clock = clock.Add(time.Minute)
		if len(windows) == 1 {
			return 1, errors.New("temporary failure")
		}
		return 2, nil
	}
	if err := job.Run(context.Background()); err == nil {
		t.Fatal("expected fanout error")
	}
	if err := job.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := job.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []time.Time{start.Add(-10 * time.Minute), start.Add(-10 * time.Minute), start.Add(time.Minute)}
	if !reflect.DeepEqual(windows, want) {
		t.Fatalf("scan windows = %v, want %v", windows, want)
	}
}

func TestIntegrityJobContinuesAfterTenantError(t *testing.T) {
	var tenants []string
	job := integrityJob{
		logger:  discardLogger(),
		tenants: []string{"t1", "t2", "t3"},
		check: func(_ context.Context, tenant string, asOf time.Time) (recon.IntegrityReport, error) {
			tenants = append(tenants, tenant)
			if asOf.Location() != time.UTC {
				t.Fatal("asOf is not UTC")
			}
			if tenant == "t1" {
				return recon.IntegrityReport{}, errors.New("temporary failure")
			}
			return recon.IntegrityReport{Mismatches: 2}, nil
		},
	}
	if err := job.Run(context.Background()); err == nil {
		t.Fatal("expected aggregate tenant error")
	}
	if !reflect.DeepEqual(tenants, []string{"t1", "t2", "t3"}) {
		t.Fatalf("checked tenants = %v", tenants)
	}
}

func TestIntegrityJobStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	job := integrityJob{
		logger:  discardLogger(),
		tenants: []string{"t1", "t2"},
		check: func(context.Context, string, time.Time) (recon.IntegrityReport, error) {
			calls++
			cancel()
			return recon.IntegrityReport{}, nil
		},
	}
	if err := job.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("checks = %d, want 1", calls)
	}
}

func TestNotifyDispatchJobPassesCancellationToDispatcher(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	dispatchErr := errors.New("dispatch failed")
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "cancellation", err: context.Canceled},
		{name: "dispatch error", err: dispatchErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			job := notifyDispatchJob{
				dispatch: func(gotCtx context.Context, limit int) error {
					calls++
					if gotCtx != ctx {
						t.Fatal("dispatch did not receive the Run context")
					}
					if limit != 100 {
						t.Fatalf("dispatch limit = %d, want 100", limit)
					}
					return tc.err
				},
				limit: 100,
			}
			if err := job.Run(ctx); !errors.Is(err, tc.err) {
				t.Fatalf("notifyDispatch error = %v, want %v", err, tc.err)
			}
			if calls != 1 {
				t.Fatalf("dispatch calls = %d, want 1", calls)
			}
		})
	}
}

func TestSchedulerPoolSearchPaths(t *testing.T) {
	for name, schemas := range map[string][]string{
		"ledger":   {"ledger_1"},
		"recon":    {"recon_1", "deposit_1", "withdraw_1", "game_1", "ledger_1"},
		"deposit":  {"deposit_1"},
		"withdraw": {"withdraw_1"},
		"game":     {"game_1"},
		"notify":   {"notify_1"},
	} {
		t.Run(name, func(t *testing.T) {
			pool, err := newSchedulerPool("postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable", schemas...)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			if got := pool.Config().ConnConfig.RuntimeParams["search_path"]; got != schemas[0] && name != "recon" {
				t.Fatalf("search_path = %q", got)
			}
			if name == "recon" && pool.Config().ConnConfig.RuntimeParams["search_path"] != "recon_1,deposit_1,withdraw_1,game_1,ledger_1" {
				t.Fatalf("recon search_path = %q", pool.Config().ConnConfig.RuntimeParams["search_path"])
			}
		})
	}
}

func TestSchedulerPoolRejectsInvalidURL(t *testing.T) {
	pool, err := newSchedulerPool("://bad", "public")
	if err == nil {
		pool.Close()
		t.Fatal("expected invalid database URL error")
	}
}
