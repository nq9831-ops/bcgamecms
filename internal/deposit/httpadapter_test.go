package deposit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHTTPAdapterQueryOrderStates(t *testing.T) {
	tests := []struct {
		name      string
		state     string
		paidMinor int64
		want      QueryResult
	}{
		{name: "pending", state: "pending", want: QueryResult{State: ChannelOrderPending}},
		{name: "paid", state: "paid", paidMinor: 777, want: QueryResult{State: ChannelOrderPaid, ChannelOrderID: "channel-1", PaidMinor: 777}},
		{name: "failed", state: "failed", want: QueryResult{State: ChannelOrderFailed}},
		{name: "not found", state: "not_found", want: QueryResult{State: ChannelOrderNotFound}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": tt.state, "channel_order_id": "channel-1", "paid_minor": tt.paidMinor,
				})
			}))
			defer server.Close()
			adapter, err := NewHTTPAdapter(HTTPAdapterConfig{
				ChannelID: "ch1", BaseURL: server.URL, Token: "secret", Timeout: time.Second,
			})
			if err != nil {
				t.Fatalf("new adapter: %v", err)
			}
			got, err := adapter.QueryOrder(context.Background(), "ch1", "order-1")
			if err != nil {
				t.Fatalf("query: %v", err)
			}
			if got != tt.want {
				t.Fatalf("result = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestHTTPAdapterQueryOrderRejectsInvalidResponses(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		{name: "illegal JSON", body: `{not-json`, wantErr: "decode channel response"},
		{name: "trailing JSON", body: `{"state":"paid","paid_minor":100}{"state":"paid"}`, wantErr: "multiple JSON values"},
		{name: "missing state", body: `{"paid_minor":100}`, wantErr: "unsupported channel state"},
		{name: "unknown state", body: `{"state":"maybe"}`, wantErr: "unsupported channel state"},
		{name: "paid without amount", body: `{"state":"paid"}`, wantErr: "positive paid_minor"},
		{name: "paid with negative amount", body: `{"state":"paid","paid_minor":-1}`, wantErr: "positive paid_minor"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()
			adapter, err := NewHTTPAdapter(HTTPAdapterConfig{
				ChannelID: "ch1", BaseURL: server.URL, Token: "secret", Timeout: time.Second,
			})
			if err != nil {
				t.Fatalf("new adapter: %v", err)
			}
			got, err := adapter.QueryOrder(context.Background(), "ch1", "order-1")
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("query error = %v, want containing %q", err, tt.wantErr)
			}
			if got != (QueryResult{}) {
				t.Fatalf("result = %+v, want zero result on error", got)
			}
		})
	}
}

func TestHTTPAdapterQueryOrderRejectsOversizedResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"state":"paid","paid_minor":100}`))
		_, _ = w.Write([]byte(strings.Repeat(" ", 1<<20)))
	}))
	defer server.Close()
	adapter, err := NewHTTPAdapter(HTTPAdapterConfig{
		ChannelID: "ch1", BaseURL: server.URL, Token: "secret", Timeout: time.Second,
	})
	if err != nil {
		t.Fatalf("new adapter: %v", err)
	}
	got, err := adapter.QueryOrder(context.Background(), "ch1", "order-1")
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("query error = %v, want response size error", err)
	}
	if got != (QueryResult{}) {
		t.Fatalf("result = %+v, want zero result on oversized response", got)
	}
}

func TestHTTPAdapterQueryOrderDoesNotFollowRedirects(t *testing.T) {
	targetRequests := make(chan *http.Request, 1)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetRequests <- r.Clone(context.Background())
		_ = json.NewEncoder(w).Encode(map[string]any{"state": "paid", "paid_minor": 100})
	}))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/redirected", http.StatusTemporaryRedirect)
	}))
	defer origin.Close()
	adapter, err := NewHTTPAdapter(HTTPAdapterConfig{
		ChannelID: "ch1", BaseURL: origin.URL, Token: "secret", Timeout: time.Second,
	})
	if err != nil {
		t.Fatalf("new adapter: %v", err)
	}
	got, err := adapter.QueryOrder(context.Background(), "ch1", "order-1")
	if err == nil {
		t.Errorf("query error = nil, want redirect to be rejected")
	}
	if got != (QueryResult{}) {
		t.Errorf("result = %+v, want zero result on redirect", got)
	}
	select {
	case req := <-targetRequests:
		if auth := req.Header.Get("Authorization"); auth != "" {
			t.Errorf("redirect target received Authorization = %q, want no credentials", auth)
		}
	default:
	}
}

func TestHTTPAdapterQueryOrderHTTPNotFound(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer server.Close()
	adapter, err := NewHTTPAdapter(HTTPAdapterConfig{
		ChannelID: "ch1", BaseURL: server.URL, Token: "secret", Timeout: time.Second,
	})
	if err != nil {
		t.Fatalf("new adapter: %v", err)
	}
	got, err := adapter.QueryOrder(context.Background(), "ch1", "order-1")
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if got != (QueryResult{State: ChannelOrderNotFound}) {
		t.Fatalf("result = %+v, want not found", got)
	}
}

func TestHTTPAdapterQueryOrderTransportErrors(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		defer server.Close()
		adapter, err := NewHTTPAdapter(HTTPAdapterConfig{
			ChannelID: "ch1", BaseURL: server.URL, Token: "secret", Timeout: 20 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("new adapter: %v", err)
		}
		started := time.Now()
		got, err := adapter.QueryOrder(context.Background(), "ch1", "order-1")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("query error = %v, want deadline exceeded", err)
		}
		if elapsed := time.Since(started); elapsed > time.Second {
			t.Fatalf("query took %s, want configured timeout to bound it", elapsed)
		}
		if got != (QueryResult{}) {
			t.Fatalf("result = %+v, want zero result on timeout", got)
		}
	})

	t.Run("connection refused", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		baseURL := server.URL
		server.Close()
		adapter, err := NewHTTPAdapter(HTTPAdapterConfig{
			ChannelID: "ch1", BaseURL: baseURL, Token: "secret", Timeout: time.Second,
		})
		if err != nil {
			t.Fatalf("new adapter: %v", err)
		}
		got, err := adapter.QueryOrder(context.Background(), "ch1", "order-1")
		if err == nil || !strings.Contains(err.Error(), "query channel") {
			t.Fatalf("query error = %v, want channel transport error", err)
		}
		if got != (QueryResult{}) {
			t.Fatalf("result = %+v, want zero result on transport error", got)
		}
	})

	t.Run("server error", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}))
		defer server.Close()
		adapter, err := NewHTTPAdapter(HTTPAdapterConfig{
			ChannelID: "ch1", BaseURL: server.URL, Token: "secret", Timeout: time.Second,
		})
		if err != nil {
			t.Fatalf("new adapter: %v", err)
		}
		got, err := adapter.QueryOrder(context.Background(), "ch1", "order-1")
		if err == nil || !strings.Contains(err.Error(), "HTTP 503") {
			t.Fatalf("query error = %v, want HTTP 503 error", err)
		}
		if got != (QueryResult{}) {
			t.Fatalf("result = %+v, want zero result on server error", got)
		}
	})
}

func TestHTTPAdapterQueryOrderProviderConformance(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		if got, want := r.URL.EscapedPath(), "/gateway/orders/order%2Fwith%20space%3F"; got != want {
			t.Errorf("escaped path = %q, want %q", got, want)
		}
		if r.URL.RawQuery != "" {
			t.Errorf("raw query = %q, want empty", r.URL.RawQuery)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer provider-token" {
			t.Errorf("Authorization = %q, want bearer provider token", got)
		}
		if got := r.Header.Get("Accept"); got != "application/json" {
			t.Errorf("Accept = %q, want application/json", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"state":" PAID ","channel_order_id":"provider-42","paid_minor":123456}`))
	}))
	defer server.Close()
	adapter, err := NewHTTPAdapter(HTTPAdapterConfig{
		ChannelID: "bank", BaseURL: server.URL + "/gateway/", Token: "provider-token", Timeout: time.Second,
	})
	if err != nil {
		t.Fatalf("new adapter: %v", err)
	}
	got, err := adapter.QueryOrder(context.Background(), "bank", "order/with space?")
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	want := QueryResult{State: ChannelOrderPaid, ChannelOrderID: "provider-42", PaidMinor: 123456}
	if got != want {
		t.Fatalf("result = %+v, want %+v", got, want)
	}
}

func TestHTTPAdapterQueryOrderRetryableHTTPStatuses(t *testing.T) {
	for _, statusCode := range []int{http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(statusCode), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "retry later", statusCode)
			}))
			defer server.Close()
			adapter, err := NewHTTPAdapter(HTTPAdapterConfig{
				ChannelID: "bank", BaseURL: server.URL, Token: "secret", Timeout: time.Second,
			})
			if err != nil {
				t.Fatalf("new adapter: %v", err)
			}
			got, err := adapter.QueryOrder(context.Background(), "bank", "order-1")
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("HTTP %d", statusCode)) {
				t.Fatalf("query error = %v, want HTTP %d", err, statusCode)
			}
			if got != (QueryResult{}) {
				t.Fatalf("result = %+v, want zero result on retryable status", got)
			}
		})
	}
}

func TestHTTPAdapterQueryOrderRejectsInvalidFieldTypes(t *testing.T) {
	for _, body := range []string{
		`{"state":200,"paid_minor":100}`,
		`{"state":"paid","paid_minor":"100"}`,
		`{"state":"paid","paid_minor":100,"channel_order_id":42}`,
		`{"state":"pending"} trailing`,
	} {
		t.Run(body, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			defer server.Close()
			adapter, err := NewHTTPAdapter(HTTPAdapterConfig{
				ChannelID: "bank", BaseURL: server.URL, Token: "secret", Timeout: time.Second,
			})
			if err != nil {
				t.Fatalf("new adapter: %v", err)
			}
			if got, err := adapter.QueryOrder(context.Background(), "bank", "order-1"); err == nil || got != (QueryResult{}) {
				t.Fatalf("query = %+v, %v; want zero result and decode error", got, err)
			}
		})
	}
}

func TestHTTPAdapterQueryOrderRejectsInvalidInputWithoutRequest(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
	}))
	defer server.Close()
	adapter, err := NewHTTPAdapter(HTTPAdapterConfig{
		ChannelID: "bank", BaseURL: server.URL, Token: "secret", Timeout: time.Second,
	})
	if err != nil {
		t.Fatalf("new adapter: %v", err)
	}
	if _, err := adapter.QueryOrder(context.Background(), "other", "order-1"); err == nil {
		t.Fatal("mismatched channel succeeded")
	}
	if _, err := adapter.QueryOrder(context.Background(), "bank", " "); err == nil {
		t.Fatal("blank order id succeeded")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := adapter.QueryOrder(ctx, "bank", "order-1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled query error = %v, want context.Canceled", err)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("provider requests = %d, want 0", got)
	}
}

func TestHTTPAdapterQueryOrderPaid(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/gateway/orders/order-123" {
			t.Errorf("request = %s %s, want GET /gateway/orders/order-123", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer channel-secret" {
			t.Errorf("Authorization = %q, want Bearer channel-secret", got)
		}
		if got := r.Header.Get("Accept"); got != "application/json" {
			t.Errorf("Accept = %q, want application/json", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"state": "paid", "channel_order_id": "channel-456", "paid_minor": 1234,
		})
	}))
	defer server.Close()

	adapter, err := NewHTTPAdapter(HTTPAdapterConfig{
		ChannelID: "bank_cn_01", BaseURL: server.URL + "/gateway/", Token: "channel-secret", Timeout: time.Second,
	})
	if err != nil {
		t.Fatalf("new adapter: %v", err)
	}
	got, err := adapter.QueryOrder(context.Background(), "bank_cn_01", "order-123")
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	want := QueryResult{State: ChannelOrderPaid, ChannelOrderID: "channel-456", PaidMinor: 1234}
	if got != want {
		t.Fatalf("result = %+v, want %+v", got, want)
	}
}
