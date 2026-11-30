package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDepositSweepJobRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/internal/sweep-deposits" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer scheduler-secret" {
			t.Errorf("Authorization = %q", got)
		}
		if r.Header.Get("X-Request-ID") == "" {
			t.Error("X-Request-ID is empty")
		}
		body, _ := io.ReadAll(r.Body)
		if string(body) != `{"limit":100}` {
			t.Errorf("body = %s", body)
		}
		_, _ = w.Write([]byte(`{"scanned":2,"paid":1}`))
	}))
	defer server.Close()

	job := depositSweepJob{client: newSchedulerHTTPClient("scheduler-secret"), endpoint: server.URL, interval: time.Minute}
	if err := job.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestServiceJobsDoNotLogResponseBodies(t *testing.T) {
	for _, tc := range []struct {
		name string
		job  func(string, *slog.Logger) Job
	}{
		{
			name: "depositSweep",
			job: func(endpoint string, logger *slog.Logger) Job {
				return depositSweepJob{client: newSchedulerHTTPClient("scheduler-secret"), endpoint: endpoint, logger: logger}
			},
		},
		{
			name: "kycExpiry",
			job: func(endpoint string, logger *slog.Logger) Job {
				return kycHTTPJob{name: "kycExpiry", client: newSchedulerHTTPClient("scheduler-secret"), endpoint: endpoint + "/internal/kyc/expire", logger: logger}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"debug_token":"scheduler-secret"}`))
			}))
			defer server.Close()
			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, nil))
			job := tc.job(server.URL, logger)
			if err := job.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(logs.String(), "scheduler-secret") {
				t.Fatalf("response body leaked into logs: %s", logs.String())
			}
			if !strings.Contains(logs.String(), `"response_bytes"`) {
				t.Fatalf("missing bounded response metadata: %s", logs.String())
			}
		})
	}
}

func TestKYCHTTPJobsRequest(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
	}{
		{name: "kycExpiry", path: "/internal/kyc/expire"},
		{name: "kycGC", path: "/internal/kyc/gc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != tc.path {
					t.Errorf("request = %s %s", r.Method, r.URL.Path)
				}
				if got := r.Header.Get("Authorization"); got != "Bearer scheduler-secret" {
					t.Errorf("Authorization = %q", got)
				}
				if r.Header.Get("X-Request-ID") == "" {
					t.Error("X-Request-ID is empty")
				}
				body, _ := io.ReadAll(r.Body)
				if string(body) != `{"limit":100}` {
					t.Errorf("body = %s", body)
				}
				_, _ = w.Write([]byte(`{"expired":1}`))
			}))
			defer server.Close()

			job := kycHTTPJob{name: tc.name, client: newSchedulerHTTPClient("scheduler-secret"), endpoint: server.URL + tc.path, interval: time.Hour}
			if job.Name() != tc.name || job.Interval() != time.Hour {
				t.Fatalf("job metadata = %s/%s", job.Name(), job.Interval())
			}
			if err := job.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestW24HTTPJobsHonorPreCanceledContext(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	jobs := []Job{
		depositSweepJob{client: newSchedulerHTTPClient(""), endpoint: server.URL},
		kycHTTPJob{name: "kycGC", client: newSchedulerHTTPClient(""), endpoint: server.URL + "/internal/kyc/gc"},
		payoutPollJob{client: newSchedulerHTTPClient(""), endpoint: server.URL, tenants: []string{"t1"}},
		&httpJobsJob{
			configs: []HTTPJobConfig{{Name: "custom", Method: http.MethodGet, URL: server.URL, Interval: time.Minute}},
			client:  newSchedulerHTTPClient(""), now: time.Now,
		},
	}
	for _, job := range jobs {
		if err := job.Run(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("%s error = %v, want context.Canceled", job.Name(), err)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("requests = %d, want 0 after cancellation", calls.Load())
	}
}

func TestPayoutPollJobPaginatesAndContinuesAfterErrors(t *testing.T) {
	var mu sync.Mutex
	listCalls := make(map[string]int)
	var payoutIDs []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer scheduler-secret" {
			t.Errorf("Authorization = %q", got)
		}
		if r.Header.Get("X-Request-ID") == "" {
			t.Error("X-Request-ID is empty")
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/internal/payout-pending":
			tenant := r.URL.Query().Get("tenant_id")
			limit := r.URL.Query().Get("limit")
			if limit != "2" && limit != "4" {
				t.Errorf("limit = %q", limit)
			}
			listCalls[tenant]++
			w.Header().Set("Content-Type", "application/json")
			switch tenant {
			case "t1":
				if limit == "2" {
					_, _ = w.Write([]byte(`{"items":[{"id":"w1","tenant_id":"t1","channel":"bank"},{"id":"w2","tenant_id":"t1","channel":"bank"}]}`))
				} else {
					_, _ = w.Write([]byte(`{"items":[{"id":"w1","tenant_id":"t1","channel":"bank"},{"id":"w2","tenant_id":"t1","channel":"bank"},{"id":"w3","tenant_id":"t1","channel":"bank"}]}`))
				}
			case "t2":
				_, _ = w.Write([]byte(`{"items":[{"id":"w4","tenant_id":"t2","channel":"bank"}]}`))
			default:
				t.Errorf("unexpected tenant %q", tenant)
			}
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/admin/withdrawals/"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/admin/withdrawals/"), "/payout")
			payoutIDs = append(payoutIDs, id)
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if len(body) != 2 || body["channel"] != "bank" || (body["tenant_id"] != "t1" && body["tenant_id"] != "t2") {
				t.Errorf("payout body = %#v", body)
			}
			if id == "w1" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if id == "w2" {
				_, _ = w.Write([]byte(`{"status":4}`))
				return
			}
			_, _ = w.Write([]byte(`{"status":2}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	job := payoutPollJob{
		client: newSchedulerHTTPClient("scheduler-secret"), endpoint: server.URL,
		tenants: []string{"t1", "t2"}, limit: 2, interval: time.Minute, logger: discardLogger(),
	}
	err := job.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "w1") {
		t.Fatalf("error = %v, want w1 failure", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(payoutIDs, []string{"w1", "w2", "w3", "w4"}) {
		t.Fatalf("payout order = %v", payoutIDs)
	}
	if listCalls["t1"] != 3 || listCalls["t2"] != 1 {
		t.Fatalf("list calls = %#v", listCalls)
	}
}

func TestPayoutPollJobContinuesAfterW22UnknownResponse(t *testing.T) {
	var mu sync.Mutex
	var payoutIDs []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"items":[{"id":"unknown","tenant_id":"t1","channel":"bank"},{"id":"next","tenant_id":"t1","channel":"bank"}]}`))
			return
		}
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/admin/withdrawals/"), "/payout")
		payoutIDs = append(payoutIDs, id)
		if id == "unknown" {
			// W22 returns 502 after recording PayoutUnknown; the order remains paying.
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{"status":2,"reference":"bank-ref"}`))
	}))
	defer server.Close()

	job := payoutPollJob{
		client: newSchedulerHTTPClient(""), endpoint: server.URL,
		tenants: []string{"t1"}, limit: 2, logger: discardLogger(),
	}
	if err := job.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("error = %v, want unknown payout failure", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(payoutIDs, []string{"unknown", "next"}) {
		t.Fatalf("payout order = %v", payoutIDs)
	}
}

func TestPayoutPollJobRejectsInvalidPayoutStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"items":[{"id":"w1","tenant_id":"t1","channel":"bank"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":99}`))
	}))
	defer server.Close()

	job := payoutPollJob{
		client: newSchedulerHTTPClient(""), endpoint: server.URL,
		tenants: []string{"t1"}, limit: 2, logger: discardLogger(),
	}
	if err := job.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "invalid payout result status 99") {
		t.Fatalf("error = %v, want invalid payout status", err)
	}
}

func TestPayoutPollJobRejectsEmptyPayoutResultAndContinues(t *testing.T) {
	var mu sync.Mutex
	var payoutIDs []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"items":[{"id":"empty","tenant_id":"t1","channel":"bank"},{"id":"next","tenant_id":"t1","channel":"bank"}]}`))
			return
		}
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/admin/withdrawals/"), "/payout")
		payoutIDs = append(payoutIDs, id)
		if id == "empty" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = w.Write([]byte(`{"status":2,"reference":"bank-ref"}`))
	}))
	defer server.Close()

	job := payoutPollJob{
		client: newSchedulerHTTPClient(""), endpoint: server.URL,
		tenants: []string{"t1"}, limit: 2, logger: discardLogger(),
	}
	if err := job.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "empty payout result") {
		t.Fatalf("error = %v, want empty payout result", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(payoutIDs, []string{"empty", "next"}) {
		t.Fatalf("payout order = %v", payoutIDs)
	}
}

func TestPayoutPollJobWarnsWhenPendingBacklogReachesLimit(t *testing.T) {
	item := `{"id":"w1","tenant_id":"t1","channel":"bank"}`
	payload := `{"items":[` + strings.TrimSuffix(strings.Repeat(item+",", payoutPollMaxLimit), ",") + `]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(payload))
			return
		}
		_, _ = w.Write([]byte(`{"status":4}`))
	}))
	defer server.Close()
	var logs bytes.Buffer
	job := payoutPollJob{
		client: newSchedulerHTTPClient(""), endpoint: server.URL,
		tenants: []string{"t1"}, limit: payoutPollMaxLimit,
		logger: slog.New(slog.NewJSONHandler(&logs, nil)),
	}
	if err := job.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "pending scan limit reached") {
		t.Fatalf("missing backlog warning: %s", logs.String())
	}
}

func TestPayoutPollJobStopsOnCancellation(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	job := payoutPollJob{client: newSchedulerHTTPClient(""), endpoint: server.URL, tenants: []string{"t1"}, limit: 2, logger: discardLogger()}
	if err := job.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("requests = %d, want 0", calls.Load())
	}
}

func TestHTTPJobsRunSeriallyAndRespectIntervals(t *testing.T) {
	var mu sync.Mutex
	var order []string
	var active atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if active.Add(1) != 1 {
			t.Error("generic HTTP jobs overlapped")
		}
		defer active.Add(-1)
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "" || r.Header.Get("X-Tenant-ID") != "t1" || r.Header.Get("X-Request-ID") == "" {
			t.Errorf("request headers/method = %s %#v", r.Method, r.Header)
		}
		body, _ := io.ReadAll(r.Body)
		if string(body) != `{"action":"run"}` {
			t.Errorf("body = %s", body)
		}
		mu.Lock()
		order = append(order, r.URL.Path)
		mu.Unlock()
		time.Sleep(time.Millisecond)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	job := httpJobsJob{
		configs: []HTTPJobConfig{
			{Name: "one", Method: http.MethodPost, URL: server.URL + "/one", Interval: time.Minute, Body: json.RawMessage(`{"action":"run"}`), TenantID: "t1"},
			{Name: "two", Method: http.MethodPost, URL: server.URL + "/two", Interval: time.Minute, Body: json.RawMessage(`{"action":"run"}`), TenantID: "t1"},
		},
		client: newSchedulerHTTPClient(""), logger: discardLogger(),
		now: func() time.Time { return now },
	}
	if err := job.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := job.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err := job.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(order, []string{"/one", "/two", "/one", "/two"}) {
		t.Fatalf("request order = %v", order)
	}
}

func TestNewJobsDisablesUnconfiguredHTTPServices(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	jobs, closePools, err := newJobs(context.Background(), schedulerTestConfig(), logger)
	if err != nil {
		t.Fatal(err)
	}
	defer closePools()
	if len(jobs) != 15 {
		t.Fatalf("jobs = %d, want 15", len(jobs))
	}
	for _, name := range []string{
		"betRecovery", "roundRecovery", "roundAdvance", "slotRecovery",
		"aviatorRoundAdvance", "racingRoundAdvance", "aviatorRefundRecovery", "racingRefundRecovery",
	} {
		found := false
		for _, job := range jobs {
			if job.Name() == name {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing %s job", name)
		}
	}
	for _, name := range []string{"depositSweep", "payoutPoll", "kycExpiry", "kycGC"} {
		if !strings.Contains(logs.String(), `"job":"`+name+`"`) || !strings.Contains(logs.String(), "not configured") {
			t.Fatalf("missing disable log for %s: %s", name, logs.String())
		}
	}
}

func TestNewJobsRegistersConfiguredHTTPServices(t *testing.T) {
	cfg := schedulerTestConfig()
	cfg.Services = Services{
		DepositURL: "https://deposit.example", WithdrawURL: "https://withdraw.example",
		AuthURL: "https://auth.example", AdminToken: "scheduler-secret",
	}
	cfg.HTTPJobs = []HTTPJobConfig{{Name: "custom", Method: http.MethodGet, URL: "https://jobs.example", Interval: time.Minute}}
	jobs, closePools, err := newJobs(context.Background(), cfg, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer closePools()
	if len(jobs) != 20 {
		t.Fatalf("jobs = %d, want 20", len(jobs))
	}
	names := make(map[string]bool, len(jobs))
	for _, job := range jobs {
		names[job.Name()] = true
	}
	for _, name := range []string{
		"betRecovery", "roundRecovery", "roundAdvance", "slotRecovery",
		"aviatorRoundAdvance", "racingRoundAdvance", "aviatorRefundRecovery", "racingRefundRecovery",
		"depositSweep", "payoutPoll", "kycExpiry", "kycGC", "httpJobs",
	} {
		if !names[name] {
			t.Fatalf("missing job %s", name)
		}
	}
}

func schedulerTestConfig() Config {
	return Config{
		Version: 1, DatabaseURL: "postgres://postgres@127.0.0.1:54329/bcgame_test_game?sslmode=disable",
		Schemas: Schemas{Deposit: "deposit", Withdraw: "withdraw", Game: "game", Promo: "promo", Notify: "notify", Recon: "recon", Ledger: "public", Auth: "auth"},
		Intervals: Intervals{
			DepositRetry: time.Minute, SettlementSweep: time.Minute,
			BetRecovery: 5 * time.Second, SlotRecovery: 30 * time.Second, RoundAdvance: 10 * time.Second,
			NotifyDispatch: time.Minute,
			PayoutPoll:     time.Minute, KYCExpiry: time.Hour, KYCGC: time.Hour,
		},
		Tenants: []string{"t1"},
	}
}

func TestNewJobsDoesNotSendAdminTokenToGenericHTTPJobs(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("generic job received internal Authorization header %q", got)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	cfg := schedulerTestConfig()
	cfg.Services.AdminToken = "scheduler-secret"
	cfg.HTTPJobs = []HTTPJobConfig{{Name: "custom", Method: http.MethodGet, URL: server.URL, Interval: time.Minute}}
	jobs, closePools, err := newJobs(context.Background(), cfg, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer closePools()
	for _, job := range jobs {
		if job.Name() == "httpJobs" {
			if err := job.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 1 {
				t.Fatalf("generic job calls = %d, want 1", calls.Load())
			}
			return
		}
	}
	t.Fatal("httpJobs was not registered")
}

func TestHTTPJobsClassifyErrorsAndContinue(t *testing.T) {
	var goodCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/client":
			w.WriteHeader(http.StatusBadRequest)
		case "/server":
			w.WriteHeader(http.StatusBadGateway)
		default:
			goodCalls.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer server.Close()
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	job := httpJobsJob{
		configs: []HTTPJobConfig{
			{Name: "client", Method: http.MethodGet, URL: server.URL + "/client", Interval: time.Minute},
			{Name: "server", Method: http.MethodGet, URL: server.URL + "/server", Interval: time.Minute},
			{Name: "network", Method: http.MethodGet, URL: deadURL, Interval: time.Minute},
			{Name: "good", Method: http.MethodGet, URL: server.URL + "/good", Interval: time.Minute},
		},
		client: newSchedulerHTTPClient(""), logger: logger,
		now: time.Now,
	}
	if err := job.Run(context.Background()); err == nil {
		t.Fatal("expected aggregated HTTP job error")
	}
	if goodCalls.Load() != 1 {
		t.Fatalf("good calls = %d, want 1", goodCalls.Load())
	}
	for _, class := range []string{"client", "server", "network"} {
		if !strings.Contains(logs.String(), `"class":"`+class+`"`) {
			t.Fatalf("missing class %q in logs: %s", class, logs.String())
		}
	}
	for _, name := range []string{"client", "server", "network", "good"} {
		if !strings.Contains(logs.String(), `"job":"`+name+`"`) {
			t.Fatalf("missing job %q in logs: %s", name, logs.String())
		}
	}
}
