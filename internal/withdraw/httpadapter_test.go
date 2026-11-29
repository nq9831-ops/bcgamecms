package withdraw

import (
	"context"
	"encoding/json"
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

func payoutTestRequest() PayoutRequest {
	return PayoutRequest{
		TenantID: "t1", WithdrawalID: "w-1", PayeeID: "payee-1", Currency: "CNY",
		AmountMinor: 980, IdempotencyKey: "withdraw-payout:w-1:1",
	}
}

func TestHTTPAdapterSubmitAndQueryMapFourStates(t *testing.T) {
	states := []struct {
		wire    string
		status  int16
		ref     string
		errCode string
	}{
		{wire: "pending", status: PayoutPending},
		{wire: "succeeded", status: PayoutSucceeded, ref: "channel-1"},
		{wire: "failed", status: PayoutFailed, errCode: "ACCOUNT_CLOSED"},
		{wire: "unknown", status: PayoutUnknown, errCode: "PROVIDER_UNKNOWN"},
	}
	for _, tc := range states {
		t.Run(tc.wire, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/gateway/payouts" {
					t.Errorf("submit request = %s %s, want POST /gateway/payouts", r.Method, r.URL.Path)
				}
				if got := r.Header.Get("Authorization"); got != "Bearer channel-secret" {
					t.Errorf("Authorization = %q", got)
				}
				if got := r.Header.Get("Idempotency-Key"); got != "withdraw-payout:w-1:1" {
					t.Errorf("Idempotency-Key = %q", got)
				}
				var body PayoutRequest
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body != payoutTestRequest() {
					t.Errorf("submit body = %+v, err=%v", body, err)
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]string{
					"status": tc.wire, "reference": tc.ref, "error_code": tc.errCode,
				})
			}))
			defer server.Close()
			adapter, err := NewHTTPAdapter(HTTPAdapterConfig{
				ChannelID: "bank", BaseURL: server.URL + "/gateway/", Token: "channel-secret", Timeout: time.Second,
			})
			if err != nil {
				t.Fatalf("new adapter: %v", err)
			}
			got, err := adapter.Submit(context.Background(), payoutTestRequest())
			want := PayoutResult{Status: tc.status, Reference: tc.ref, ErrorCode: tc.errCode}
			if err != nil || got != want {
				t.Fatalf("submit = %+v, err=%v; want %+v", got, err, want)
			}
		})
	}

	for _, tc := range states {
		t.Run("query_"+tc.wire, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/gateway/payouts/w-1" {
					t.Errorf("query request = %s %s, want GET /gateway/payouts/w-1", r.Method, r.URL.Path)
				}
				if got := r.Header.Get("Authorization"); got != "Bearer channel-secret" {
					t.Errorf("Authorization = %q", got)
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]string{
					"status": tc.wire, "reference": tc.ref, "error_code": tc.errCode,
				})
			}))
			defer server.Close()
			adapter, err := NewHTTPAdapter(HTTPAdapterConfig{
				ChannelID: "bank", BaseURL: server.URL + "/gateway", Token: "channel-secret", Timeout: time.Second,
			})
			if err != nil {
				t.Fatalf("new adapter: %v", err)
			}
			got, err := adapter.Query(context.Background(), payoutTestRequest())
			want := PayoutResult{Status: tc.status, Reference: tc.ref, ErrorCode: tc.errCode}
			if err != nil || got != want {
				t.Fatalf("query = %+v, err=%v; want %+v", got, err, want)
			}
		})
	}
}

func TestHTTPAdapterUnknownResponsesNeverSucceed(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
		body       string
	}{
		{name: "unrecognized_state", statusCode: http.StatusOK, body: `{"status":"probably-paid"}`},
		{name: "success_without_reference", statusCode: http.StatusOK, body: `{"status":"succeeded"}`},
		{name: "server_error_with_success_body", statusCode: http.StatusBadGateway, body: `{"status":"succeeded","reference":"untrusted"}`},
		{name: "malformed_json", statusCode: http.StatusOK, body: `{`},
		{name: "trailing_json", statusCode: http.StatusOK, body: `{"status":"pending"} {"status":"succeeded","reference":"untrusted"}`},
		{name: "unknown_response_field", statusCode: http.StatusOK, body: `{"status":"pending","surprise":true}`},
		{name: "oversized_response", statusCode: http.StatusOK, body: `{"status":"pending","error_code":"` + strings.Repeat("x", 1<<20) + `"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.statusCode)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			adapter, err := NewHTTPAdapter(HTTPAdapterConfig{BaseURL: server.URL, Token: "secret", Timeout: time.Second})
			if err != nil {
				t.Fatalf("new adapter: %v", err)
			}
			for _, call := range []struct {
				name string
				fn   func(context.Context, PayoutRequest) (PayoutResult, error)
			}{{"submit", adapter.Submit}, {"query", adapter.Query}} {
				got, err := call.fn(context.Background(), payoutTestRequest())
				if err == nil || got.Status != PayoutUnknown || got.Reference != "" {
					t.Fatalf("%s = %+v, err=%v; want unknown without reference and error", call.name, got, err)
				}
				if strings.Contains(err.Error(), "secret") {
					t.Fatalf("error leaked token: %v", err)
				}
			}
		})
	}
}

func TestHTTPAdapterProviderRequestConformance(t *testing.T) {
	for _, operation := range []string{"submit", "query"} {
		t.Run(operation, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("Authorization"); got != "Bearer provider-token" {
					t.Errorf("Authorization = %q, want bearer provider token", got)
				}
				if got := r.Header.Get("Accept"); got != "application/json" {
					t.Errorf("Accept = %q, want application/json", got)
				}
				if got := r.Header.Get("Idempotency-Key"); got != "idem/with space?" {
					t.Errorf("Idempotency-Key = %q", got)
				}
				if operation == "submit" {
					if r.Method != http.MethodPost || r.URL.EscapedPath() != "/gateway/payouts" {
						t.Errorf("submit request = %s %s", r.Method, r.URL.EscapedPath())
					}
					if got := r.Header.Get("Content-Type"); got != "application/json" {
						t.Errorf("Content-Type = %q, want application/json", got)
					}
					var got PayoutRequest
					if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
						t.Errorf("decode submit body: %v", err)
					}
					want := PayoutRequest{
						TenantID: "tenant-1", WithdrawalID: "w/1", PayeeID: "payee-1", Currency: "CNY",
						AmountMinor: 123456, IdempotencyKey: "idem/with space?",
					}
					if got != want {
						t.Errorf("submit body = %+v, want %+v", got, want)
					}
				} else {
					if r.Method != http.MethodGet || r.URL.EscapedPath() != "/gateway/payouts/w%2F1" {
						t.Errorf("query request = %s %s", r.Method, r.URL.EscapedPath())
					}
					if got := r.Header.Get("Content-Type"); got != "" {
						t.Errorf("query Content-Type = %q, want empty", got)
					}
					body, err := io.ReadAll(r.Body)
					if err != nil || len(body) != 0 {
						t.Errorf("query body = %q, err=%v; want empty", body, err)
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":"pending"}`))
			}))
			defer server.Close()
			adapter, err := NewHTTPAdapter(HTTPAdapterConfig{
				ChannelID: "bank", BaseURL: server.URL + "/gateway/", Token: "provider-token", Timeout: time.Second,
			})
			if err != nil {
				t.Fatalf("new adapter: %v", err)
			}
			request := PayoutRequest{
				TenantID: "tenant-1", WithdrawalID: "w/1", PayeeID: "payee-1", Currency: "CNY",
				AmountMinor: 123456, IdempotencyKey: "idem/with space?",
			}
			call := adapter.Submit
			if operation == "query" {
				call = adapter.Query
			}
			got, err := call(context.Background(), request)
			if err != nil || got != (PayoutResult{Status: PayoutPending}) {
				t.Fatalf("%s = %+v, %v; want pending", operation, got, err)
			}
		})
	}
}

func TestHTTPAdapterRetryableHTTPStatusesReturnUnknown(t *testing.T) {
	for _, statusCode := range []int{http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(statusCode), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "retry later", statusCode)
			}))
			defer server.Close()
			adapter, err := NewHTTPAdapter(HTTPAdapterConfig{BaseURL: server.URL, Token: "secret", Timeout: time.Second})
			if err != nil {
				t.Fatalf("new adapter: %v", err)
			}
			for _, call := range []struct {
				name string
				fn   func(context.Context, PayoutRequest) (PayoutResult, error)
			}{{"submit", adapter.Submit}, {"query", adapter.Query}} {
				got, err := call.fn(context.Background(), payoutTestRequest())
				if err == nil || got.Status != PayoutUnknown || got.Reference != "" || got.ErrorCode != "PAYOUT_HTTP_STATUS" {
					t.Fatalf("%s = %+v, %v; want unknown PAYOUT_HTTP_STATUS", call.name, got, err)
				}
			}
		})
	}
}

func TestHTTPAdapterRejectsInvalidResponseFieldTypes(t *testing.T) {
	for _, body := range []string{
		`{"status":2,"reference":"provider-1"}`,
		`{"status":"succeeded","reference":42}`,
		`{"status":"failed","error_code":500}`,
		`{"status":"pending"} trailing`,
	} {
		t.Run(body, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			defer server.Close()
			adapter, err := NewHTTPAdapter(HTTPAdapterConfig{BaseURL: server.URL, Token: "secret", Timeout: time.Second})
			if err != nil {
				t.Fatalf("new adapter: %v", err)
			}
			for _, call := range []struct {
				name string
				fn   func(context.Context, PayoutRequest) (PayoutResult, error)
			}{{"submit", adapter.Submit}, {"query", adapter.Query}} {
				got, err := call.fn(context.Background(), payoutTestRequest())
				if err == nil || got.Status != PayoutUnknown || got.Reference != "" || got.ErrorCode != "PAYOUT_HTTP_RESPONSE" {
					t.Fatalf("%s = %+v, %v; want unknown PAYOUT_HTTP_RESPONSE", call.name, got, err)
				}
			}
		})
	}
}

func TestHTTPAdapterTimeoutReturnsUnknown(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	}))
	defer func() {
		close(release)
		server.Close()
	}()
	adapter, err := NewHTTPAdapter(HTTPAdapterConfig{BaseURL: server.URL, Token: "secret", Timeout: 20 * time.Millisecond})
	if err != nil {
		t.Fatalf("new adapter: %v", err)
	}
	for _, call := range []struct {
		name string
		fn   func(context.Context, PayoutRequest) (PayoutResult, error)
	}{{"submit", adapter.Submit}, {"query", adapter.Query}} {
		started := time.Now()
		got, err := call.fn(context.Background(), payoutTestRequest())
		if err == nil || !errors.Is(err, context.DeadlineExceeded) || got.Status != PayoutUnknown {
			t.Fatalf("%s = %+v, err=%v; want deadline error and unknown", call.name, got, err)
		}
		if elapsed := time.Since(started); elapsed > time.Second {
			t.Fatalf("%s timeout took %s", call.name, elapsed)
		}
	}
}

func TestHTTPAdapterTransportFailureReturnsUnknown(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	baseURL := server.URL
	server.Close()
	adapter, err := NewHTTPAdapter(HTTPAdapterConfig{BaseURL: baseURL, Token: "secret", Timeout: time.Second})
	if err != nil {
		t.Fatalf("new adapter: %v", err)
	}
	got, err := adapter.Submit(context.Background(), payoutTestRequest())
	if err == nil || got.Status != PayoutUnknown {
		t.Fatalf("submit = %+v, err=%v; want unknown", got, err)
	}
}

func TestHTTPAdapterCanceledContextDoesNotSubmit(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"status":"succeeded","reference":"unexpected"}`))
	}))
	defer server.Close()
	adapter, err := NewHTTPAdapter(HTTPAdapterConfig{BaseURL: server.URL, Token: "secret", Timeout: time.Second})
	if err != nil {
		t.Fatalf("new adapter: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := adapter.Submit(ctx, payoutTestRequest())
	if !errors.Is(err, context.Canceled) || got.Status != PayoutUnknown || calls.Load() != 0 {
		t.Fatalf("submit = %+v, err=%v, calls=%d", got, err, calls.Load())
	}
}

func TestParseHTTPAdapterConfigs(t *testing.T) {
	configs, err := ParseHTTPAdapterConfigs(`{
		"bank":{"base_url":"https://bank.example/gateway/","token":"bank-token","timeout":"250ms"},
		"wallet":{"base_url":"http://127.0.0.1:8080","token":"wallet-token","timeout":"750ms"}
	}`)
	if err != nil {
		t.Fatalf("parse configs: %v", err)
	}
	if len(configs) != 2 || configs["bank"].ChannelID != "bank" || configs["bank"].BaseURL != "https://bank.example/gateway/" ||
		configs["bank"].Token != "bank-token" || configs["bank"].Timeout != 250*time.Millisecond {
		t.Fatalf("bank config = %+v", configs["bank"])
	}
	if configs["wallet"].Timeout != 750*time.Millisecond {
		t.Fatalf("wallet timeout = %s, want 750ms", configs["wallet"].Timeout)
	}

	for _, raw := range []string{"", "  ", "{}"} {
		configs, err := ParseHTTPAdapterConfigs(raw)
		if err != nil || len(configs) != 0 {
			t.Fatalf("ParseHTTPAdapterConfigs(%q) = %v, %v; want empty", raw, configs, err)
		}
	}
}

func TestParseHTTPAdapterConfigsRejectsInvalidInput(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{name: "malformed_json", raw: `{`},
		{name: "trailing_json", raw: `{} {}`},
		{name: "null", raw: `null`},
		{name: "not_object", raw: `[]`},
		{name: "empty_channel", raw: `{" ":{"base_url":"https://bank.example","token":"secret"}}`},
		{name: "unknown_channel_field", raw: `{"bank":{"base_url":"https://bank.example","token":"secret","extra":true}}`},
		{name: "unknown_top_level_field", raw: `{"version":1}`},
		{name: "missing_base_url", raw: `{"bank":{"token":"secret"}}`},
		{name: "relative_url", raw: `{"bank":{"base_url":"/payouts","token":"secret"}}`},
		{name: "unsupported_scheme", raw: `{"bank":{"base_url":"ftp://bank.example","token":"secret"}}`},
		{name: "missing_host", raw: `{"bank":{"base_url":"https://","token":"secret"}}`},
		{name: "url_credentials", raw: `{"bank":{"base_url":"https://user:pass@bank.example","token":"secret"}}`},
		{name: "url_query", raw: `{"bank":{"base_url":"https://bank.example?token=secret","token":"secret"}}`},
		{name: "url_fragment", raw: `{"bank":{"base_url":"https://bank.example#secret","token":"secret"}}`},
		{name: "missing_token", raw: `{"bank":{"base_url":"https://bank.example"}}`},
		{name: "missing_timeout", raw: `{"bank":{"base_url":"https://bank.example","token":"secret"}}`},
		{name: "empty_token", raw: `{"bank":{"base_url":"https://bank.example","token":" "}}`},
		{name: "token_header_injection", raw: `{"bank":{"base_url":"https://bank.example","token":"secret\r\nX-Evil: yes"}}`},
		{name: "invalid_timeout", raw: `{"bank":{"base_url":"https://bank.example","token":"secret","timeout":"later"}}`},
		{name: "zero_timeout", raw: `{"bank":{"base_url":"https://bank.example","token":"secret","timeout":"0s"}}`},
		{name: "negative_timeout", raw: `{"bank":{"base_url":"https://bank.example","token":"secret","timeout":"-1s"}}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseHTTPAdapterConfigs(tc.raw); err == nil {
				t.Fatalf("ParseHTTPAdapterConfigs(%s) succeeded, want fail-fast error", tc.raw)
			}
		})
	}
}

func TestParseHTTPAdapterConfigsDoesNotLeakSecrets(t *testing.T) {
	_, err := ParseHTTPAdapterConfigs(`{"bank":{"base_url":"https://user:url-password@bank.example","token":"bearer-secret"}}`)
	if err == nil {
		t.Fatal("URL credentials must fail validation")
	}
	if strings.Contains(err.Error(), "url-password") || strings.Contains(err.Error(), "bearer-secret") {
		t.Fatalf("validation error leaked credentials: %v", err)
	}
}

func TestHTTPAdapterRejectsInvalidConfiguration(t *testing.T) {
	for _, cfg := range []HTTPAdapterConfig{
		{ChannelID: "bank", Token: "secret"},
		{ChannelID: "bank", BaseURL: "not-a-url", Token: "secret"},
		{ChannelID: "bank", BaseURL: "https://bank.example"},
		{ChannelID: "bank", BaseURL: "https://bank.example", Token: "secret", Timeout: -time.Second},
	} {
		if _, err := NewHTTPAdapter(cfg); err == nil {
			t.Fatalf("NewHTTPAdapter(%+v) succeeded, want validation error", cfg)
		}
	}
}

func ExampleParseHTTPAdapterConfigs() {
	configs, err := ParseHTTPAdapterConfigs(`{"bank":{"base_url":"https://bank.example","token":"secret","timeout":"3s"}}`)
	if err != nil {
		fmt.Println(err)
		return
	}
	adapter, err := NewHTTPAdapter(configs["bank"])
	fmt.Println(adapter != nil, err)
	// Output: true <nil>
}
