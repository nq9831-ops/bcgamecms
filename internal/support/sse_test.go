package support

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"bcgame/internal/api"
)

type safeRecorder struct {
	mu         sync.Mutex
	header     http.Header
	body       bytes.Buffer
	code       int
	firstFlush chan struct{}
	once       sync.Once
}

func newSafeRecorder() *safeRecorder {
	return &safeRecorder{header: make(http.Header), firstFlush: make(chan struct{})}
}

func (r *safeRecorder) Header() http.Header { return r.header }

func (r *safeRecorder) WriteHeader(code int) {
	r.mu.Lock()
	if r.code == 0 {
		r.code = code
	}
	r.mu.Unlock()
	r.once.Do(func() { close(r.firstFlush) })
}

func (r *safeRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.code == 0 {
		r.code = http.StatusOK
	}
	return r.body.Write(p)
}

func (r *safeRecorder) Flush() { r.once.Do(func() { close(r.firstFlush) }) }

func (r *safeRecorder) snapshot() (int, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	code := r.code
	if code == 0 {
		code = http.StatusOK
	}
	return code, r.body.String()
}

func withFastSSE(t *testing.T) {
	t.Helper()
	oldHeartbeat, oldPoll, oldCap := sseHeartbeatInterval, ssePollInterval, sseMaxConcurrentPerUser
	sseHeartbeatInterval = 20 * time.Millisecond
	ssePollInterval = 5 * time.Millisecond
	sseMaxConcurrentPerUser = 3
	t.Cleanup(func() {
		sseHeartbeatInterval, ssePollInterval, sseMaxConcurrentPerUser = oldHeartbeat, oldPoll, oldCap
	})
}

func startSSE(t *testing.T, env *testCSSessionEnv, ctx context.Context, path string, rec *safeRecorder, headerID string) func() {
	t.Helper()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	if headerID != "" {
		req.Header.Set("Last-Event-ID", headerID)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		env.mux.ServeHTTP(rec, req)
	}()
	select {
	case <-rec.firstFlush:
	case <-time.After(2 * time.Second):
		t.Fatal("SSE handler did not flush")
	}
	return func() {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("SSE handler did not stop")
		}
	}
}

func TestSSEResumeBacklogAndGoneWindow(t *testing.T) {
	withFastSSE(t)
	env := setupCSSession(t)
	ctx := api.WithIdentity(context.Background(), api.Identity{TenantID: "t1", UserID: "u1"})
	session := createCSSession(t, env, ctx, map[string]any{"channel": "h5"}, nil)
	first, _, err := env.store.AppendChatMessage(context.Background(), "t1", session.ID, SenderUser, "u1", "text/plain", "第一条", "")
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := env.store.AppendChatMessage(context.Background(), "t1", session.ID, SenderAgent, "a1", "text/plain", "第二条", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := env.store.CheckSSEResume(context.Background(), "t1", session.ID, first.ID, time.Now()); err != nil {
		t.Fatalf("resume within window: %v", err)
	}
	rec := newSafeRecorder()
	ctxStream, cancel := context.WithCancel(ctx)
	stop := startSSE(t, env, ctxStream, "/v1/support/sessions/"+session.ID+"/events?after_seq="+strconv.FormatInt(first.ID, 10), rec, "")
	deadline := time.Now().Add(time.Second)
	var code int
	var body string
	for time.Now().Before(deadline) {
		code, body = rec.snapshot()
		if strings.Contains(body, "id: "+strconv.FormatInt(second.ID, 10)) {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	if code != http.StatusOK || !strings.Contains(body, "id: "+strconv.FormatInt(second.ID, 10)) || strings.Contains(body, "第一条") {
		t.Fatalf("backlog: code=%d body=%q", code, body)
	}
	cancel()
	stop()

	if _, err := env.pool.Exec(context.Background(), `UPDATE support_messages SET created_at=$1 WHERE id=$2`, time.Now().Add(-6*time.Minute), first.ID); err != nil {
		t.Fatal(err)
	}
	if err := env.store.CheckSSEResume(context.Background(), "t1", session.ID, first.ID, time.Now()); !errors.Is(err, ErrSSEGone) {
		t.Fatalf("stale cursor must be 410: %v", err)
	}
	staleRec := newSafeRecorder()
	staleReq := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/support/sessions/"+session.ID+"/events", nil)
	staleReq.Header.Set("Last-Event-ID", strconv.FormatInt(first.ID, 10))
	env.mux.ServeHTTP(staleRec, staleReq)
	code, body = staleRec.snapshot()
	if code != http.StatusGone {
		t.Fatalf("stale stream: %d %q", code, body)
	}
}

func TestSSERejectsUnassignedAgentAndHeartbeats(t *testing.T) {
	withFastSSE(t)
	env := setupCSSession(t)
	upsertAgent(t, env, "t1", "a1", AgentStatusOnline, []string{"deposit"}, 5)
	ctx := api.WithIdentity(context.Background(), api.Identity{TenantID: "t1", UserID: "u1"})
	session := createCSSession(t, env, ctx, map[string]any{"channel": "h5", "skill_group": "deposit"}, nil)
	other := WithAgentContext(context.Background(), "t1", "a2")
	forbidden := csRequest(t, env, other, http.MethodGet, "/v1/support/sessions/"+session.ID+"/events", nil, nil)
	if forbidden.Code != http.StatusForbidden {
		t.Fatalf("unassigned agent subscription: %d %s", forbidden.Code, forbidden.Body.String())
	}
	rec := newSafeRecorder()
	streamCtx, cancel := context.WithCancel(ctx)
	stop := startSSE(t, env, streamCtx, "/v1/support/sessions/"+session.ID+"/events", rec, "")
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if _, body := rec.snapshot(); strings.Contains(body, ": keep-alive") {
			cancel()
			stop()
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	cancel()
	stop()
	t.Fatal("heartbeat comment frame missing")
}

func TestSSEPerUserConcurrencyLimit(t *testing.T) {
	withFastSSE(t)
	oldCap := sseMaxConcurrentPerUser
	sseMaxConcurrentPerUser = 1
	t.Cleanup(func() { sseMaxConcurrentPerUser = oldCap })
	env := setupCSSession(t)
	ctx := api.WithIdentity(context.Background(), api.Identity{TenantID: "t1", UserID: "u1"})
	first := createCSSession(t, env, ctx, map[string]any{"channel": "h5"}, nil)
	second := createCSSession(t, env, ctx, map[string]any{"channel": "h5"}, nil)
	rec := newSafeRecorder()
	streamCtx, cancel := context.WithCancel(ctx)
	stop := startSSE(t, env, streamCtx, "/v1/support/sessions/"+first.ID+"/events", rec, "")
	blocked := csRequest(t, env, ctx, http.MethodGet, "/v1/support/sessions/"+second.ID+"/events", nil, nil)
	if blocked.Code != http.StatusTooManyRequests {
		t.Fatalf("concurrency cap: %d %s", blocked.Code, blocked.Body.String())
	}
	cancel()
	stop()
}
