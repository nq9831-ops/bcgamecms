package gateway

import (
	"sync"
	"sync/atomic"
	"testing"
)

func TestServerCloseRunsClosersOnceConcurrently(t *testing.T) {
	env := newTestEnv(t, testConfig())
	var canada28Calls, slotCalls, replacedCalls atomic.Int64
	closers := []func(){
		func() { canada28Calls.Add(1) },
		func() { slotCalls.Add(1) },
		nil,
	}
	opts := env.opts
	opts.Closers = closers
	srv, err := NewServer(opts)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	// NewServer must not retain the caller's slice.
	closers[0] = func() { replacedCalls.Add(1) }
	closers[1] = func() { replacedCalls.Add(1) }

	const callers = 32
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(callers)
	for i := 0; i < callers; i++ {
		go func() {
			defer wg.Done()
			<-start
			srv.Close()
		}()
	}
	close(start)
	wg.Wait()
	srv.Close()

	if got := canada28Calls.Load(); got != 1 {
		t.Errorf("Canada28 closer calls = %d, want 1", got)
	}
	if got := slotCalls.Load(); got != 1 {
		t.Errorf("slot closer calls = %d, want 1", got)
	}
	if got := replacedCalls.Load(); got != 0 {
		t.Errorf("replacement closer calls = %d, want 0", got)
	}

	var nilServer *Server
	nilServer.Close()
}
