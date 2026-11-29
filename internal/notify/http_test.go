package notify_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"bcgame/internal/notify"
)

func TestHTTPSenderPostsProviderContract(t *testing.T) {
	for _, channel := range []notify.Channel{notify.ChannelEmail, notify.ChannelSMS} {
		t.Run(string(channel), func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/notifications" {
					t.Errorf("request = %s %s, want POST /notifications", r.Method, r.URL.Path)
				}
				if got := r.Header.Get("Authorization"); got != "Bearer provider-secret" {
					t.Errorf("Authorization = %q", got)
				}
				if got := r.Header.Get("Content-Type"); got != "application/json" {
					t.Errorf("Content-Type = %q, want application/json", got)
				}
				var wire map[string]json.RawMessage
				decoder := json.NewDecoder(r.Body)
				decoder.UseNumber()
				if err := decoder.Decode(&wire); err != nil {
					t.Errorf("decode request: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if len(wire) != 6 {
					t.Errorf("wire fields = %v, want event_id/topic/recipient/subject/body/payload", wire)
				}
				for key, want := range map[string]string{
					"event_id": "event-1", "topic": "deposit.credited", "recipient": "user-1",
					"subject": "Credit", "body": "Credited",
				} {
					var got string
					if err := json.Unmarshal(wire[key], &got); err != nil || got != want {
						t.Errorf("%s = %q, err=%v, want %q", key, got, err, want)
					}
				}
				var payload map[string]any
				decoder = json.NewDecoder(strings.NewReader(string(wire["payload"])))
				decoder.UseNumber()
				if err := decoder.Decode(&payload); err != nil {
					t.Errorf("decode payload: %v", err)
				}
				if got := payload["amount_minor"]; got != json.Number("9007199254740993") {
					t.Errorf("amount_minor = %#v, want exact json.Number", got)
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer server.Close()

			sender, err := notify.NewHTTPSender(channel, notify.HTTPConfig{
				URL: server.URL + "/notifications", Token: "provider-secret", Timeout: time.Second,
			})
			if err != nil {
				t.Fatalf("NewHTTPSender: %v", err)
			}
			err = sender.Send(context.Background(), notify.Message{
				EventID: "event-1", Topic: "deposit.credited", UserID: "user-1", Subject: "Credit", Body: "Credited",
				Payload: map[string]any{"amount_minor": json.Number("9007199254740993")},
			})
			if err != nil {
				t.Fatalf("Send: %v", err)
			}
			if got := requests.Load(); got != 1 {
				t.Fatalf("requests = %d, want 1", got)
			}
		})
	}
}

func TestHTTPSenderClassifiesProviderStatus(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		retryable  bool
		statusCode int
	}{
		{name: "bad request", status: http.StatusBadRequest, statusCode: http.StatusBadRequest},
		{name: "rate limited", status: http.StatusTooManyRequests, retryable: true, statusCode: http.StatusTooManyRequests},
		{name: "server error", status: http.StatusInternalServerError, retryable: true, statusCode: http.StatusInternalServerError},
		{name: "unavailable", status: http.StatusServiceUnavailable, retryable: true, statusCode: http.StatusServiceUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte("private provider response with recipient PII"))
			}))
			defer server.Close()
			sender, err := notify.NewHTTPSender(notify.ChannelEmail, notify.HTTPConfig{
				URL: server.URL, Token: "provider-secret", Timeout: time.Second,
			})
			if err != nil {
				t.Fatal(err)
			}
			err = sender.Send(context.Background(), notify.Message{UserID: "recipient-pii", Body: "private body"})
			if err == nil {
				t.Fatal("Send succeeded for failing provider status")
			}
			if notify.IsTemporary(err) != tt.retryable || notify.IsPermanent(err) == tt.retryable {
				t.Fatalf("classification temporary=%v permanent=%v, want retryable=%v", notify.IsTemporary(err), notify.IsPermanent(err), tt.retryable)
			}
			var deliveryErr *notify.DeliveryError
			if !errors.As(err, &deliveryErr) || deliveryErr.StatusCode != tt.statusCode || deliveryErr.Channel != notify.ChannelEmail {
				t.Fatalf("delivery error = %#v, want channel email and status %d", deliveryErr, tt.statusCode)
			}
			for _, private := range []string{"provider-secret", "recipient-pii", "private body", "private provider response"} {
				if strings.Contains(err.Error(), private) {
					t.Fatalf("error exposed %q: %v", private, err)
				}
			}
		})
	}
}

func TestHTTPSenderClassifiesUnencodablePayloadAsPermanent(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	sender, err := notify.NewHTTPSender(notify.ChannelEmail, notify.HTTPConfig{
		URL: server.URL, Token: "provider-secret", Timeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	err = sender.Send(context.Background(), notify.Message{Payload: map[string]any{"invalid": make(chan int)}})
	if err == nil || !notify.IsPermanent(err) || notify.IsTemporary(err) {
		t.Fatalf("encoding error = %v, want permanent", err)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("requests = %d, want 0 for an unencodable message", got)
	}
}

func TestHTTPSenderClassifiesTimeoutAsTemporary(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer server.Close()
	defer close(release)
	sender, err := notify.NewHTTPSender(notify.ChannelSMS, notify.HTTPConfig{
		URL: server.URL, Token: "provider-secret", Timeout: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	err = sender.Send(context.Background(), notify.Message{UserID: "recipient-pii", Body: "private body"})
	if err == nil || !notify.IsTemporary(err) || notify.IsPermanent(err) {
		t.Fatalf("timeout error = %v, want temporary", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout error = %v, want context.DeadlineExceeded", err)
	}
	for _, private := range []string{"provider-secret", "recipient-pii", "private body"} {
		if strings.Contains(err.Error(), private) {
			t.Fatalf("error exposed %q: %v", private, err)
		}
	}
}

func TestHTTPSenderClassifiesNetworkFailureWithoutExposingURL(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	providerURL := server.URL + "?credential=query-secret"
	server.Close()
	sender, err := notify.NewHTTPSender(notify.ChannelEmail, notify.HTTPConfig{
		URL: providerURL, Token: "provider-secret", Timeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	err = sender.Send(context.Background(), notify.Message{UserID: "recipient-pii", Body: "private body"})
	if err == nil || !notify.IsTemporary(err) || notify.IsPermanent(err) {
		t.Fatalf("network error = %v, want temporary", err)
	}
	for _, private := range []string{"provider-secret", "query-secret", "recipient-pii", "private body"} {
		if strings.Contains(err.Error(), private) {
			t.Fatalf("error exposed %q: %v", private, err)
		}
	}
}

func TestHTTPSenderDoesNotFollowProviderRedirects(t *testing.T) {
	var redirected atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect-target" {
			redirected.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Location", "/redirect-target")
		w.WriteHeader(http.StatusFound)
	}))
	defer server.Close()
	sender, err := notify.NewHTTPSender(notify.ChannelSMS, notify.HTTPConfig{
		URL: server.URL, Token: "provider-secret", Timeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	err = sender.Send(context.Background(), notify.Message{})
	if err == nil || !notify.IsPermanent(err) || notify.IsTemporary(err) {
		t.Fatalf("redirect error = %v, want permanent", err)
	}
	if got := redirected.Load(); got != 0 {
		t.Fatalf("redirect target requests = %d, want 0", got)
	}
}

func TestHTTPSenderRejectsMalformedSuccessResponse(t *testing.T) {
	for _, channel := range []notify.Channel{notify.ChannelEmail, notify.ChannelSMS} {
		t.Run(string(channel), func(t *testing.T) {
			for _, tc := range []struct {
				name string
				body string
			}{
				{name: "invalid JSON", body: `{"accepted":`},
				{name: "array", body: `[]`},
				{name: "scalar", body: `"accepted"`},
				{name: "null", body: `null`},
			} {
				t.Run(tc.name, func(t *testing.T) {
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write([]byte(tc.body))
					}))
					defer server.Close()
					sender, err := notify.NewHTTPSender(channel, notify.HTTPConfig{
						URL: server.URL, Token: "provider-secret", Timeout: time.Second,
					})
					if err != nil {
						t.Fatal(err)
					}
					err = sender.Send(context.Background(), notify.Message{UserID: "recipient-pii"})
					if err == nil || !notify.IsPermanent(err) || notify.IsTemporary(err) {
						t.Fatalf("malformed success response error = %v, want permanent", err)
					}
					var deliveryErr *notify.DeliveryError
					if !errors.As(err, &deliveryErr) || deliveryErr.StatusCode != http.StatusOK || deliveryErr.Channel != channel {
						t.Fatalf("delivery error = %#v, want channel %s and HTTP 200", deliveryErr, channel)
					}
					if strings.Contains(err.Error(), "recipient-pii") || strings.Contains(err.Error(), "accepted") {
						t.Fatalf("malformed response details leaked: %v", err)
					}
				})
			}
		})
	}
}

func TestHTTPSenderAcceptsEmptyOrObjectSuccessResponse(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{name: "no content", status: http.StatusNoContent},
		{name: "empty OK", status: http.StatusOK},
		{name: "accepted object", status: http.StatusAccepted, body: `{"id":"provider-1"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			sender, err := notify.NewHTTPSender(notify.ChannelEmail, notify.HTTPConfig{
				URL: server.URL, Token: "provider-secret", Timeout: time.Second,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := sender.Send(context.Background(), notify.Message{}); err != nil {
				t.Fatalf("Send: %v", err)
			}
		})
	}
}

func TestHTTPSenderParsesRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		name   string
		header string
		min    time.Duration
		max    time.Duration
	}{
		{name: "delta seconds", header: "7", min: 7 * time.Second, max: 7 * time.Second},
		{name: "HTTP date", header: time.Now().Add(30 * time.Second).UTC().Format(http.TimeFormat), min: 20 * time.Second, max: 31 * time.Second},
		{name: "invalid", header: "later"},
		{name: "negative", header: "-1"},
		{name: "past date", header: time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", tc.header)
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			defer server.Close()
			sender, err := notify.NewHTTPSender(notify.ChannelSMS, notify.HTTPConfig{
				URL: server.URL, Token: "provider-secret", Timeout: time.Second,
			})
			if err != nil {
				t.Fatal(err)
			}
			err = sender.Send(context.Background(), notify.Message{})
			var deliveryErr *notify.DeliveryError
			if !errors.As(err, &deliveryErr) {
				t.Fatalf("Send error = %v, want DeliveryError", err)
			}
			if deliveryErr.RetryAfter < tc.min || deliveryErr.RetryAfter > tc.max {
				t.Fatalf("RetryAfter = %v, want between %v and %v", deliveryErr.RetryAfter, tc.min, tc.max)
			}
		})
	}
}

func TestNewHTTPSenderRejectsInvalidConfig(t *testing.T) {
	tests := []struct {
		name    string
		channel notify.Channel
		cfg     notify.HTTPConfig
	}{
		{name: "unsupported channel", channel: notify.ChannelInApp, cfg: notify.HTTPConfig{URL: "https://provider.test/send", Token: "secret", Timeout: time.Second}},
		{name: "missing endpoint", channel: notify.ChannelEmail, cfg: notify.HTTPConfig{Token: "secret", Timeout: time.Second}},
		{name: "blank endpoint", channel: notify.ChannelSMS, cfg: notify.HTTPConfig{URL: "  ", Token: "secret", Timeout: time.Second}},
		{name: "relative URL", channel: notify.ChannelEmail, cfg: notify.HTTPConfig{URL: "/send", Token: "secret", Timeout: time.Second}},
		{name: "unsupported scheme", channel: notify.ChannelEmail, cfg: notify.HTTPConfig{URL: "ftp://provider.test/send", Token: "secret", Timeout: time.Second}},
		{name: "missing host", channel: notify.ChannelSMS, cfg: notify.HTTPConfig{URL: "https:///send", Token: "secret", Timeout: time.Second}},
		{name: "URL credentials", channel: notify.ChannelEmail, cfg: notify.HTTPConfig{URL: "https://user:pass@provider.test/send", Token: "secret", Timeout: time.Second}},
		{name: "empty token", channel: notify.ChannelEmail, cfg: notify.HTTPConfig{URL: "https://provider.test/send", Timeout: time.Second}},
		{name: "blank token", channel: notify.ChannelSMS, cfg: notify.HTTPConfig{URL: "https://provider.test/send", Token: "  ", Timeout: time.Second}},
		{name: "token carriage return", channel: notify.ChannelEmail, cfg: notify.HTTPConfig{URL: "https://provider.test/send", Token: "secret\r", Timeout: time.Second}},
		{name: "token newline", channel: notify.ChannelSMS, cfg: notify.HTTPConfig{URL: "https://provider.test/send", Token: "secret\ninjected", Timeout: time.Second}},
		{name: "token control character", channel: notify.ChannelEmail, cfg: notify.HTTPConfig{URL: "https://provider.test/send", Token: "secret\tvalue", Timeout: time.Second}},
		{name: "zero timeout", channel: notify.ChannelEmail, cfg: notify.HTTPConfig{URL: "https://provider.test/send", Token: "secret"}},
		{name: "negative timeout", channel: notify.ChannelSMS, cfg: notify.HTTPConfig{URL: "https://provider.test/send", Token: "secret", Timeout: -time.Second}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := notify.NewHTTPSender(tt.channel, tt.cfg); err == nil {
				t.Fatal("NewHTTPSender accepted invalid config")
			}
		})
	}
}
