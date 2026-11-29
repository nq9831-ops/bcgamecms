package main

import (
	"context"
	"errors"
	"testing"
)

type fakeMigrator struct {
	batches []int
	err     error
	calls   int
}

func (f *fakeMigrator) MigrateKYCIndexHashes(context.Context, int) (int, error) {
	f.calls++
	if f.err != nil {
		return 0, f.err
	}
	if len(f.batches) == 0 {
		return 0, nil
	}
	count := f.batches[0]
	f.batches = f.batches[1:]
	return count, nil
}

func TestMigrateAllStopsAtZero(t *testing.T) {
	migrator := &fakeMigrator{batches: []int{2, 1}}
	total, err := migrateAll(context.Background(), migrator, 2)
	if err != nil || total != 3 || migrator.calls != 3 {
		t.Fatalf("migrateAll = %d, %v, calls=%d", total, err, migrator.calls)
	}
}

func TestMigrateAllRejectsInvalidBatchAndPropagatesErrors(t *testing.T) {
	if _, err := migrateAll(context.Background(), &fakeMigrator{}, 0); err == nil {
		t.Fatal("zero batch size must fail")
	}
	want := errors.New("migration failed")
	migrator := &fakeMigrator{err: want}
	if _, err := migrateAll(context.Background(), migrator, 10); !errors.Is(err, want) {
		t.Fatalf("migration error = %v", err)
	}
}
