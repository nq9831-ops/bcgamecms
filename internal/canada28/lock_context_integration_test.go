package canada28

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"bcgame/internal/draw"

	"github.com/jackc/pgx/v5"
)

type advisoryLockTraceKey struct{}

type advisoryLockTracer struct {
	once       sync.Once
	lockSQL    string
	startedSQL string
	started    chan struct{}
	afterLock  func()
}

func (r *advisoryLockTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if r.started != nil && strings.Contains(data.SQL, r.startedSQL) {
		r.started <- struct{}{}
	}
	if strings.Contains(data.SQL, r.lockSQL) {
		return context.WithValue(ctx, advisoryLockTraceKey{}, true)
	}
	return ctx
}

func (r *advisoryLockTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	matched, _ := ctx.Value(advisoryLockTraceKey{}).(bool)
	if data.Err == nil && matched {
		r.once.Do(r.afterLock)
	}
}

func TestCancelledVoidReleasesAdvisoryLockForNextCaller(t *testing.T) {
	env := setup(t, strings.NewReader(strings.Repeat("\x00", 4096)))
	now := time.Now()
	env.seed(t, now.Add(time.Hour), now.Add(2*time.Hour))
	period := env.create(t)

	lockHeld := make(chan struct{})
	allowReturn := make(chan struct{})
	tracer := &advisoryLockTracer{
		lockSQL:    "pg_advisory_lock(",
		startedSQL: "pg_advisory_lock(",
		started:    make(chan struct{}, 4),
		afterLock: func() {
			close(lockHeld)
			<-allowReturn
		},
	}
	service := tracedCanadaService(t, env, tracer)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := service.Void(ctx, "t1", period.ID, "cancelled operator request")
		done <- err
	}()
	select {
	case <-lockHeld:
	case <-time.After(5 * time.Second):
		t.Fatal("Void did not acquire its advisory lock")
	}
	<-tracer.started

	conn, err := env.pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	key := periodLockKey("t1", period.ID)
	var acquired bool
	if err := conn.QueryRow(context.Background(), `SELECT pg_try_advisory_lock(hashtextextended($1,0))`, key).Scan(&acquired); err != nil {
		t.Fatal(err)
	}
	if acquired {
		t.Fatal("test connection acquired a lock still held by Void")
	}

	waiterCtx, waiterCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer waiterCancel()
	waiterDone := make(chan error, 1)
	go func() {
		_, err := service.Void(waiterCtx, "t1", period.ID, "waiting operator request")
		waiterDone <- err
	}()
	select {
	case <-tracer.started:
	case <-time.After(5 * time.Second):
		t.Fatal("waiting Void did not reach the advisory lock")
	}

	cancel()
	close(allowReturn)
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled Void error = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled Void did not return")
	}
	select {
	case err := <-waiterDone:
		if err != nil && !errors.Is(err, draw.ErrInvalidTransition) {
			t.Fatalf("waiting Void error = %v, want success or invalid transition", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiting Void did not proceed after cancellation")
	}
	if err := conn.QueryRow(context.Background(), `SELECT pg_try_advisory_lock(hashtextextended($1,0))`, key).Scan(&acquired); err != nil {
		t.Fatal(err)
	}
	if !acquired {
		t.Fatal("cancelled Void leaked its session advisory lock")
	}
	if _, err := conn.Exec(context.Background(), `SELECT pg_advisory_unlock(hashtextextended($1,0))`, key); err != nil {
		t.Fatal(err)
	}
}
