package notify_test

import (
	"context"
	"encoding/json"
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

func TestNewHTTPSenderRejectsInvalidConfig(t *testing.T) {
	tests := []struct {
		name    string
		channel notify.Channel
		cfg     notify.HTTPConfig
	}{
		{name: "unsupported channel", channel: notify.ChannelInApp, cfg: notify.HTTPConfig{URL: "https://provider.test/send", Token: "secret", Timeout: time.Second}},
		{name: "relative URL", channel: notify.ChannelEmail, cfg: notify.HTTPConfig{URL: "/send", Token: "secret", Timeout: time.Second}},
		{name: "unsupported scheme", channel: notify.ChannelEmail, cfg: notify.HTTPConfig{URL: "ftp://provider.test/send", Token: "secret", Timeout: time.Second}},
		{name: "missing host", channel: notify.ChannelSMS, cfg: notify.HTTPConfig{URL: "https:///send", Token: "secret", Timeout: time.Second}},
		{name: "URL credentials", channel: notify.ChannelEmail, cfg: notify.HTTPConfig{URL: "https://user:pass@provider.test/send", Token: "secret", Timeout: time.Second}},
		{name: "empty token", channel: notify.ChannelEmail, cfg: notify.HTTPConfig{URL: "https://provider.test/send", Timeout: time.Second}},
		{name: "blank token", channel: notify.ChannelSMS, cfg: notify.HTTPConfig{URL: "https://provider.test/send", Token: "  ", Timeout: time.Second}},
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
