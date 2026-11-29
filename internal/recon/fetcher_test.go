package recon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHTTPStatementFetcherGetsCSVWithETagAndToken(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer secret-token" || r.Header.Get("If-None-Match") != `"v1"` {
			t.Errorf("request = %s auth=%q etag=%q", r.Method, r.Header.Get("Authorization"), r.Header.Get("If-None-Match"))
		}
		w.Header().Set("Content-Type", "text/csv")
		w.Header().Set("ETag", `"v2"`)
		_, _ = io.WriteString(w, "channel_order_id,order_id,amount,currency,status,occurred_at\nch-1,wd-1,100,CNY,SUCCESS,2026-01-10T00:00:00Z\n")
	}))
	defer server.Close()
	fetcher := NewHTTPStatementFetcher(2 * time.Second)
	statement, err := fetcher.Fetch(context.Background(), Source{
		Name: "bank", URL: server.URL, Format: "csv", ETag: `"v1"`, Headers: map[string]string{"Authorization": "Bearer secret-token"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if statement.Format != "csv" || statement.ETag != `"v2"` || !strings.Contains(string(statement.Body), "ch-1") || requests.Load() != 1 {
		t.Fatalf("statement = %+v requests=%d", statement, requests.Load())
	}
}

func TestHTTPStatementFetcherNotModified(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	}))
	defer server.Close()
	_, err := NewHTTPStatementFetcher(time.Second).Fetch(context.Background(), Source{URL: server.URL, ETag: `"v1"`})
	if !errors.Is(err, ErrNotModified) {
		t.Fatalf("error = %v, want ErrNotModified", err)
	}
}

func TestHTTPStatementFetcherRejectsFailuresWithoutLeakingSecrets(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		want    error
	}{
		{name: "unauthorized", want: ErrStatementRejected, handler: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, "secret-token")
		}},
		{name: "too large", want: ErrStatementTooLarge, handler: func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, strings.Repeat("x", 17))
		}},
		{name: "truncated", want: io.ErrUnexpectedEOF, handler: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "14")
			_, _ = io.WriteString(w, "short")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(tc.handler)
			defer server.Close()
			fetcher := NewHTTPStatementFetcher(time.Second)
			fetcher.MaxBytes = 16
			_, err := fetcher.Fetch(context.Background(), Source{URL: server.URL + "?token=secret-token", Headers: map[string]string{"Authorization": "Bearer secret-token"}})
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			if strings.Contains(fmt.Sprint(err), "secret-token") {
				t.Fatalf("error leaked credentials: %v", err)
			}
		})
	}
}

func TestHTTPStatementFetcherTimesOutAndRejectsUnsafeURL(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
	}))
	defer server.Close()
	_, err := NewHTTPStatementFetcher(10*time.Millisecond).Fetch(context.Background(), Source{URL: server.URL})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout error = %v", err)
	}
	for _, raw := range []string{"file:///etc/passwd", "not-a-url", "https://user:pass@example.com/statement"} {
		if _, err := NewHTTPStatementFetcher(time.Second).Fetch(context.Background(), Source{URL: raw}); err == nil {
			t.Fatalf("unsafe URL %q accepted", raw)
		}
	}
}
