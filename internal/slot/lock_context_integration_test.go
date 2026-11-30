package slot

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type slotAdvisoryLockTraceKey struct{}

type slotAdvisoryLockTracer struct {
	once       sync.Once
	lockSQL    string
	startedSQL string
	started    chan struct{}
	afterLock  func()
}

func (r *slotAdvisoryLockTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if r.started != nil && strings.Contains(data.SQL, r.startedSQL) {
		r.started <- struct{}{}
	}
	if strings.Contains(data.SQL, r.lockSQL) {
		return context.WithValue(ctx, slotAdvisoryLockTraceKey{}, true)
	}
	return ctx
}

func (r *slotAdvisoryLockTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	matched, _ := ctx.Value(slotAdvisoryLockTraceKey{}).(bool)
	if data.Err == nil && matched {
		r.once.Do(r.afterLock)
	}
}

func tracedSlotService(t *testing.T, env *testEnv, tracer pgx.QueryTracer) *Service {
	t.Helper()
	cfg := env.pool.Config().Copy()
	cfg.ConnConfig.Tracer = tracer
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	service := NewService(pool, env.games, env.ledger)
	t.Cleanup(service.Close)
	return service
}

func waitForSlotLock(t *testing.T, held <-chan struct{}) {
	t.Helper()
	select {
	case <-held:
	case <-time.After(5 * time.Second):
		t.Fatal("slot operation did not acquire its advisory lock")
	}
}

func trySlotLock(t *testing.T, conn *pgxpool.Conn, key string) bool {
	t.Helper()
	var acquired bool
	if err := conn.QueryRow(context.Background(), `SELECT pg_try_advisory_lock(hashtextextended($1,0))`, key).Scan(&acquired); err != nil {
		t.Fatal(err)
	}
	return acquired
}

func unlockSlotLock(t *testing.T, conn *pgxpool.Conn, key string) {
	t.Helper()
	if _, err := conn.Exec(context.Background(), `SELECT pg_advisory_unlock(hashtextextended($1,0))`, key); err != nil {
		t.Fatal(err)
	}
}

func TestCancelledSaveConfigReleasesAdvisoryLockForNextCaller(t *testing.T) {
	env := setupSlot(t, strings.NewReader(strings.Repeat("\x00", 4096)))
	cfg, err := DefaultConfig(FruitMachineGameID)
	if err != nil {
		t.Fatal(err)
	}
	lockHeld := make(chan struct{})
	allowReturn := make(chan struct{})
	tracer := &slotAdvisoryLockTracer{
		lockSQL:    "pg_advisory_lock(",
		startedSQL: "pg_advisory_lock(",
		started:    make(chan struct{}, 8),
		afterLock: func() {
			close(lockHeld)
			<-allowReturn
		},
	}
	service := tracedSlotService(t, env, tracer)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := service.SaveConfig(ctx, "t1", cfg)
		done <- err
	}()
	waitForSlotLock(t, lockHeld)
	<-tracer.started

	conn, err := env.pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	key := configLockKey("t1", FruitMachineGameID)
	if trySlotLock(t, conn, key) {
		t.Fatal("test connection acquired a lock still held by SaveConfig")
	}
	waiterCtx, waiterCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer waiterCancel()
	waiterDone := make(chan error, 1)
	var saved VersionedConfig
	go func() {
		var err error
		saved, err = service.SaveConfig(waiterCtx, "t1", cfg)
		waiterDone <- err
	}()
	select {
	case <-tracer.started:
	case <-time.After(5 * time.Second):
		t.Fatal("waiting SaveConfig did not reach the advisory lock")
	}
	cancel()
	close(allowReturn)
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled SaveConfig error = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled SaveConfig did not return")
	}
	select {
	case err := <-waiterDone:
		if err != nil {
			t.Fatalf("waiting SaveConfig could not use released lock: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiting SaveConfig did not proceed after cancellation")
	}
	if saved.Version != 1 {
		t.Fatalf("waiting config version = %d, want 1", saved.Version)
	}
	if !trySlotLock(t, conn, key) {
		t.Fatal("cancelled SaveConfig leaked its session advisory lock")
	}
	unlockSlotLock(t, conn, key)
}

func TestCancelledSpinReleasesSpinAndSharedConfigLocks(t *testing.T) {
	env := setupSlot(t, strings.NewReader(strings.Repeat("\x00", 4096)))
	env.saveDefault(t, FruitMachineGameID)
	env.seedSpin(t, FruitMachineGameID)
	request := env.spinRequest("cancelled-spin-lock")
	lockHeld := make(chan struct{})
	allowReturn := make(chan struct{})
	tracer := &slotAdvisoryLockTracer{
		lockSQL:    "pg_advisory_lock_shared(",
		startedSQL: "pg_advisory_lock(",
		started:    make(chan struct{}, 8),
		afterLock: func() {
			close(lockHeld)
			<-allowReturn
		},
	}
	service := tracedSlotService(t, env, tracer)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := service.Spin(ctx, request)
		done <- err
	}()
	waitForSlotLock(t, lockHeld)
	<-tracer.started

	conn, err := env.pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	spinKey := spinLockKey(request.TenantID, request.IdempotencyKey)
	configKey := configLockKey(request.TenantID, request.GameID)
	if trySlotLock(t, conn, spinKey) || trySlotLock(t, conn, configKey) {
		t.Fatal("test connection acquired a lock still held by Spin")
	}
	waiterCtx, waiterCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer waiterCancel()
	type spinResult struct {
		spin Spin
		err  error
	}
	waiterDone := make(chan spinResult, 1)
	go func() {
		spin, err := service.Spin(waiterCtx, request)
		waiterDone <- spinResult{spin: spin, err: err}
	}()
	select {
	case <-tracer.started:
	case <-time.After(5 * time.Second):
		t.Fatal("waiting Spin did not reach the advisory lock")
	}
	cancel()
	close(allowReturn)
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled Spin error = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled Spin did not return")
	}
	var next spinResult
	select {
	case next = <-waiterDone:
		if next.err != nil {
			t.Fatalf("waiting Spin could not use released locks: %v", next.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiting Spin did not proceed after cancellation")
	}
	if next.spin.ID == "" || next.spin.Status != SpinStatusSettled {
		t.Fatalf("waiting spin = %+v, want a settled spin", next.spin)
	}
	if !trySlotLock(t, conn, spinKey) {
		t.Fatal("cancelled Spin leaked its session spin lock")
	}
	unlockSlotLock(t, conn, spinKey)
	if !trySlotLock(t, conn, configKey) {
		t.Fatal("cancelled Spin leaked its shared config lock")
	}
	unlockSlotLock(t, conn, configKey)
}
