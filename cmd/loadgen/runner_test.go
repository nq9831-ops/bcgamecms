package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func runnerTestConfig(t *testing.T, baseURL, scenario string) Config {
	t.Helper()
	cfg, err := parseConfig([]string{
		"-base-url", baseURL,
		"-scenario", scenario,
		"-duration", "100ms",
		"-timeout", "1s",
		"-poll-interval", "1ms",
	})
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	return cfg
}

func writeRunnerTokens(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tokens.txt")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write tokens: %v", err)
	}
	return path
}

func TestNewLoadGeneratorLoadsTokensOnlyForTokenScenarios(t *testing.T) {
	t.Run("read", func(t *testing.T) {
		cfg := runnerTestConfig(t, "http://127.0.0.1", "read")
		cfg.TokensFile = writeRunnerTokens(t, "one\ntwo\n")
		g, err := newLoadGenerator(cfg)
		if err != nil {
			t.Fatalf("newLoadGenerator: %v", err)
		}
		if !reflect.DeepEqual(g.tokens, []string{"one", "two"}) {
			t.Errorf("tokens = %#v, want [one two]", g.tokens)
		}
		if g.client.Timeout != cfg.Timeout {
			t.Errorf("client timeout = %s, want %s", g.client.Timeout, cfg.Timeout)
		}
		if g.client.CheckRedirect == nil {
			t.Fatal("client CheckRedirect is nil")
		}
		req, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1", nil)
		if err := g.client.CheckRedirect(req, nil); err != http.ErrUseLastResponse {
			t.Errorf("CheckRedirect error = %v, want http.ErrUseLastResponse", err)
		}
	})

	t.Run("bet", func(t *testing.T) {
		cfg := runnerTestConfig(t, "http://127.0.0.1", "bet")
		cfg.TokensFile = writeRunnerTokens(t, "bet-token\n")
		g, err := newLoadGenerator(cfg)
		if err != nil {
			t.Fatalf("newLoadGenerator: %v", err)
		}
		if !reflect.DeepEqual(g.tokens, []string{"bet-token"}) {
			t.Errorf("tokens = %#v, want [bet-token]", g.tokens)
		}
	})

	t.Run("login ignores tokens file", func(t *testing.T) {
		cfg := runnerTestConfig(t, "http://127.0.0.1", "login")
		cfg.TokensFile = filepath.Join(t.TempDir(), "missing.txt")
		g, err := newLoadGenerator(cfg)
		if err != nil {
			t.Fatalf("newLoadGenerator: %v", err)
		}
		if len(g.tokens) != 0 {
			t.Errorf("login tokens = %#v, want none", g.tokens)
		}
	})
}

func TestNewLoadGeneratorRejectsInvalidSetup(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Config)
	}{
		{name: "invalid base URL", mutate: func(cfg *Config) { cfg.BaseURL = "ftp://127.0.0.1" }},
		{name: "zero concurrency", mutate: func(cfg *Config) { cfg.Concurrency = 0 }},
		{name: "zero duration", mutate: func(cfg *Config) { cfg.Duration = 0 }},
		{name: "zero timeout", mutate: func(cfg *Config) { cfg.Timeout = 0 }},
		{name: "invalid scenario", mutate: func(cfg *Config) { cfg.Scenario = "unknown" }},
		{name: "negative poll max", mutate: func(cfg *Config) { cfg.PollMax = -1 }},
		{name: "zero poll interval", mutate: func(cfg *Config) { cfg.PollInterval = 0 }},
		{name: "zero amount", mutate: func(cfg *Config) { cfg.AmountMinor = 0 }},
		{name: "empty login prefix", mutate: func(cfg *Config) { cfg.UsernamePrefix = "" }},
		{name: "login prefix starts with digit", mutate: func(cfg *Config) { cfg.UsernamePrefix = "1load" }},
		{name: "login prefix has hyphen", mutate: func(cfg *Config) { cfg.UsernamePrefix = "load-test" }},
		{name: "login prefix has space", mutate: func(cfg *Config) { cfg.UsernamePrefix = "load test" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := runnerTestConfig(t, "http://127.0.0.1", "login")
			tt.mutate(&cfg)
			if _, err := newLoadGenerator(cfg); err == nil {
				t.Fatal("newLoadGenerator succeeded, want error")
			}
		})
	}

	for _, scenario := range []string{"read", "bet"} {
		t.Run(scenario+" missing tokens", func(t *testing.T) {
			cfg := runnerTestConfig(t, "http://127.0.0.1", scenario)
			cfg.TokensFile = filepath.Join(t.TempDir(), "missing.txt")
			if _, err := newLoadGenerator(cfg); err == nil {
				t.Fatal("newLoadGenerator succeeded, want tokens error")
			}
		})
	}
}

func TestTokenForWorkerRotatesAndHandlesNoTokens(t *testing.T) {
	g := &loadGenerator{tokens: []string{"one", "two", "three"}}
	want := []string{"one", "two", "three", "one", "two", "three"}
	for worker, expected := range want {
		if got := g.tokenForWorker(worker); got != expected {
			t.Errorf("tokenForWorker(%d) = %q, want %q", worker, got, expected)
		}
	}
	g.tokens = nil
	if got := g.tokenForWorker(3); got != "" {
		t.Errorf("tokenForWorker with no tokens = %q, want empty", got)
	}
}

func TestDoSendsJSONAuthAndMergedHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if r.URL.RequestURI() != "/echo" {
			t.Errorf("path = %q, want /echo", r.URL.RequestURI())
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", got)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer token-1" {
			t.Errorf("Authorization = %q, want Bearer token-1", got)
		}
		if got := r.Header.Get("X-Test"); got != "merged" {
			t.Errorf("X-Test = %q, want merged", got)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		if got, want := string(body), `{"hello":"world"}`; got != want {
			t.Errorf("body = %s, want %s", got, want)
		}
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer server.Close()

	g := newScenarioGenerator(t, server.URL, "login")
	status, body, err := g.do(context.Background(), http.MethodPost, "/echo", map[string]string{"hello": "world"}, "token-1", map[string]string{"X-Test": "merged"})
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	if status != http.StatusAccepted {
		t.Errorf("status = %d, want %d", status, http.StatusAccepted)
	}
	if got, want := string(body), `{"ok":true}`; got != want {
		t.Errorf("response body = %s, want %s", got, want)
	}
	report := g.stats.snapshot("login", time.Second)
	if report.Requests != 1 || !reflect.DeepEqual(report.StatusCodes, map[string]int{"202": 1}) {
		t.Errorf("stats = %+v, want one 202 request", report)
	}
}

func TestDoLimitsResponseBodyToOneMiB(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, strings.Repeat("x", (1<<20)+128))
	}))
	defer server.Close()

	g := newScenarioGenerator(t, server.URL, "login")
	status, body, err := g.do(context.Background(), http.MethodGet, "/large", nil, "", nil)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	if status != http.StatusOK {
		t.Errorf("status = %d, want 200", status)
	}
	if got := len(body); got != 1<<20 {
		t.Errorf("body length = %d, want %d", got, 1<<20)
	}
}

func TestDoTransportErrorUsesStatusZero(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	baseURL := server.URL
	server.Close()

	g := newScenarioGenerator(t, baseURL, "login")
	status, _, err := g.do(context.Background(), http.MethodGet, "/unavailable", nil, "", nil)
	if err == nil {
		t.Fatal("do succeeded, want transport error")
	}
	if status != 0 {
		t.Errorf("status = %d, want 0", status)
	}
	report := g.stats.snapshot("login", time.Second)
	if report.Requests != 1 || !reflect.DeepEqual(report.StatusCodes, map[string]int{"0": 1}) {
		t.Errorf("stats = %+v, want one status-0 request", report)
	}
	if report.ErrorRate != 1 {
		t.Errorf("error rate = %v, want 1", report.ErrorRate)
	}
}

func TestDoDoesNotFollowRedirects(t *testing.T) {
	var finalRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/final" {
			finalRequests.Add(1)
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Redirect(w, r, "/final", http.StatusFound)
	}))
	defer server.Close()

	g := newScenarioGenerator(t, server.URL, "login")
	status, _, err := g.do(context.Background(), http.MethodGet, "/start", nil, "", nil)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	if status != http.StatusFound {
		t.Errorf("status = %d, want 302", status)
	}
	if got := finalRequests.Load(); got != 0 {
		t.Errorf("redirect target requests = %d, want 0", got)
	}
}

func TestRunCancellationInterruptsInFlightRequest(t *testing.T) {
	entered := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(entered) })
		<-r.Context().Done()
	}))
	defer server.Close()

	g := newScenarioGenerator(t, server.URL, "read")
	g.cfg.Concurrency = 1
	g.cfg.Duration = time.Second
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- g.Run(ctx) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("request did not start")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run error = %v, want nil", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not return after cancellation")
	}
	report := g.stats.snapshot("read", time.Second)
	if report.Requests != 1 || !reflect.DeepEqual(report.StatusCodes, map[string]int{"0": 1}) {
		t.Errorf("stats = %+v, want one canceled status-0 request", report)
	}
}

func TestRunReturnsFirstWorkerErrorAfterAllWorkersFinish(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	g := newScenarioGenerator(t, server.URL, "read")
	g.cfg.Concurrency = 3
	g.cfg.Duration = 30 * time.Millisecond
	err := g.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "returned status 503, want 200") {
		t.Fatalf("Run error = %v, want first worker scenario error", err)
	}
	if report := g.stats.snapshot("read", time.Second); report.Requests < 3 || report.Iterations != 0 || report.ErrorRate != 1 {
		t.Errorf("report = %+v, want failed requests from all workers and no iterations", report)
	}
}

func TestRunReturnsClientTimeoutWhileRunContextIsActive(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(30 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	g := newScenarioGenerator(t, server.URL, "read")
	g.cfg.Concurrency = 1
	g.cfg.Duration = 60 * time.Millisecond
	g.cfg.Timeout = 5 * time.Millisecond
	g.client.Timeout = g.cfg.Timeout
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := g.Run(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run error = %v, want per-request client timeout", err)
	}
	if ctx.Err() != nil {
		t.Fatal("parent context is done, want client timeout with active run context")
	}
}

func TestRunDurationCompletionIgnoresCanceledInFlightRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()

	g := newScenarioGenerator(t, server.URL, "read")
	g.cfg.Concurrency = 1
	g.cfg.Duration = 20 * time.Millisecond
	g.cfg.Timeout = time.Second
	if err := g.Run(context.Background()); err != nil {
		t.Fatalf("Run error = %v, want nil for normal duration completion", err)
	}
}

func TestRunCancellationInterruptsFailureBackoff(t *testing.T) {
	var requests atomic.Int32
	firstRequest := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		once.Do(func() { close(firstRequest) })
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	g := newScenarioGenerator(t, server.URL, "read")
	g.cfg.Concurrency = 1
	g.cfg.Duration = time.Second
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- g.Run(ctx) }()
	select {
	case <-firstRequest:
	case <-time.After(time.Second):
		t.Fatal("first request did not start")
	}
	time.Sleep(5 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "returned status 503") {
			t.Fatalf("Run error = %v, want first failure before cancellation", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Run did not return promptly after cancellation during failure backoff")
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("requests before cancellation = %d, want 1 with failure backoff", got)
	}
}

func TestRunCLIExitCodesAndReport(t *testing.T) {
	t.Run("config error", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		if got := run([]string{"-base-url", "ftp://127.0.0.1"}, &stdout, &stderr); got != 2 {
			t.Fatalf("run exit code = %d, want 2", got)
		}
		if stdout.Len() != 0 {
			t.Errorf("stdout = %q, want empty", stdout.String())
		}
		if stderr.Len() == 0 {
			t.Error("stderr is empty, want config error")
		}
	})

	t.Run("setup error", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		args := []string{
			"-base-url", "http://127.0.0.1",
			"-scenario", "read",
			"-tokens-file", filepath.Join(t.TempDir(), "missing.txt"),
		}
		if got := run(args, &stdout, &stderr); got != 2 {
			t.Fatalf("run exit code = %d, want 2", got)
		}
		if stdout.Len() != 0 {
			t.Errorf("stdout = %q, want empty", stdout.String())
		}
	})

	t.Run("success", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"data":[]}`)
		}))
		defer server.Close()
		tokens := writeRunnerTokens(t, "cli-token\n")
		var stdout, stderr bytes.Buffer
		args := []string{
			"-base-url", server.URL,
			"-scenario", "read",
			"-tokens-file", tokens,
			"-duration", "10ms",
			"-timeout", "1s",
			"-concurrency", "2",
		}
		if got := run(args, &stdout, &stderr); got != 0 {
			t.Fatalf("run exit code = %d, want 0; stderr=%s", got, stderr.String())
		}
		var report Report
		if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
			t.Fatalf("decode report: %v; stdout=%s", err, stdout.String())
		}
		if report.Scenario != "read" || report.Requests == 0 {
			t.Errorf("report = %+v, want read scenario with requests", report)
		}
		if strings.Contains(stdout.String(), "cli-token") {
			t.Error("report contains token")
		}
	})

	t.Run("all requests fail", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer server.Close()
		tokens := writeRunnerTokens(t, "cli-token\n")
		var stdout, stderr bytes.Buffer
		args := []string{
			"-base-url", server.URL,
			"-scenario", "read",
			"-tokens-file", tokens,
			"-duration", "20ms",
			"-timeout", "1s",
			"-concurrency", "1",
		}
		if got := run(args, &stdout, &stderr); got != 1 {
			t.Fatalf("run exit code = %d, want 1; stderr=%s", got, stderr.String())
		}
		var report Report
		if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
			t.Fatalf("decode report: %v; stdout=%s", err, stdout.String())
		}
		if report.Requests == 0 || report.Iterations != 0 || report.ErrorRate != 1 {
			t.Errorf("report = %+v, want failed requests, no iterations, and error rate 1", report)
		}
		if stderr.Len() == 0 {
			t.Error("stderr is empty, want runtime error")
		}
	})

	t.Run("report error", func(t *testing.T) {
		args := []string{
			"-base-url", "http://127.0.0.1:1",
			"-scenario", "login",
			"-duration", "1ms",
			"-timeout", "10ms",
		}
		var stderr bytes.Buffer
		if got := run(args, failingReportWriter{err: fmt.Errorf("write failed")}, &stderr); got != 1 {
			t.Fatalf("run exit code = %d, want 1", got)
		}
	})
}

func TestRunDoesNotExceedConfiguredConcurrency(t *testing.T) {
	var active atomic.Int32
	var maximum atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current := active.Add(1)
		defer active.Add(-1)
		for {
			previous := maximum.Load()
			if current <= previous || maximum.CompareAndSwap(previous, current) {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"data":[]}`)
	}))
	defer server.Close()

	g := newScenarioGenerator(t, server.URL, "read")
	g.cfg.Concurrency = 3
	g.cfg.Duration = 40 * time.Millisecond
	if err := g.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := maximum.Load(); got != 3 {
		t.Errorf("maximum concurrent requests = %d, want exactly 3", got)
	}
	report := g.stats.snapshot("read", time.Second)
	if report.Iterations == 0 {
		t.Error("iterations = 0, want successful read iterations")
	}
	if report.Iterations*5 > report.Requests {
		t.Errorf("iterations imply more requests than observed: iterations=%d requests=%d", report.Iterations, report.Requests)
	}
}
