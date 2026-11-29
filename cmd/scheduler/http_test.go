package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSchedulerHTTPClientSendsExpectedRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/internal/run" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer scheduler-secret" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("X-Request-ID"); got == "" {
			t.Error("X-Request-ID is empty")
		}
		if got := r.Header.Get("X-Tenant-ID"); got != "t1" {
			t.Errorf("X-Tenant-ID = %q", got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q", got)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		if string(body) != `{"limit":100}` {
			t.Errorf("body = %s", body)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	client := newSchedulerHTTPClient("scheduler-secret")
	body, err := client.do(context.Background(), http.MethodPost, server.URL+"/internal/run", []byte(`{"limit":100}`), "t1")
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != `{"ok":true}` {
		t.Fatalf("response = %s", body)
	}
	if client.client.Timeout != 10*time.Second {
		t.Fatalf("timeout = %s", client.client.Timeout)
	}
}

func TestSchedulerHTTPClientRejectsOversizedResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", maxHTTPResponseBytes+1)))
	}))
	defer server.Close()

	_, err := newSchedulerHTTPClient("").do(context.Background(), http.MethodGet, server.URL, nil, "")
	if err == nil {
		t.Fatal("expected oversized response error")
	}
	if got := classifyHTTPError(err); got != "protocol" {
		t.Fatalf("class = %q, want protocol", got)
	}
}

func TestSchedulerHTTPClientClassifiesFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		class  string
	}{
		{name: "client", status: http.StatusBadRequest, class: "client"},
		{name: "server", status: http.StatusInternalServerError, class: "server"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
			}))
			defer server.Close()
			_, err := newSchedulerHTTPClient("").do(context.Background(), http.MethodGet, server.URL, nil, "")
			if err == nil {
				t.Fatal("expected HTTP status error")
			}
			if got := classifyHTTPError(err); got != tc.class {
				t.Fatalf("class = %q, want %q", got, tc.class)
			}
		})
	}

	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := server.URL
	server.Close()
	_, err := newSchedulerHTTPClient("").do(context.Background(), http.MethodGet, url, nil, "")
	if err == nil {
		t.Fatal("expected network error")
	}
	if got := classifyHTTPError(err); got != "network" {
		t.Fatalf("class = %q, want network", got)
	}
}

func TestSchedulerHTTPClientDoesNotFollowRedirects(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/start" {
			w.Header().Set("Location", "/redirected")
			w.WriteHeader(http.StatusFound)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	_, err := newSchedulerHTTPClient("scheduler-secret").do(context.Background(), http.MethodGet, server.URL+"/start", nil, "")
	if err == nil {
		t.Fatal("expected redirect to be rejected")
	}
	if got := classifyHTTPError(err); got != "protocol" {
		t.Fatalf("class = %q, want protocol", got)
	}
	if calls.Load() != 1 {
		t.Fatalf("requests = %d, want 1 without following redirect", calls.Load())
	}
}

func TestSchedulerHTTPClientNetworkErrorsDoNotLeakURL(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	endpoint := server.URL + "?token=scheduler-secret"
	server.Close()

	_, err := newSchedulerHTTPClient("").do(context.Background(), http.MethodGet, endpoint, nil, "")
	if err == nil {
		t.Fatal("expected network error")
	}
	if strings.Contains(err.Error(), "scheduler-secret") {
		t.Fatalf("network error leaked URL credentials: %v", err)
	}
	if got := classifyHTTPError(err); got != "network" {
		t.Fatalf("class = %q, want network", got)
	}
}

func TestSchedulerHTTPClientHonorsContextCancellation(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := newSchedulerHTTPClient("").do(ctx, http.MethodGet, server.URL, nil, "")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("requests = %d, want 0", calls.Load())
	}
}
