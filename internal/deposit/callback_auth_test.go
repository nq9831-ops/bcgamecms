package deposit

import (
	"strings"
	"testing"
	"time"
)

func TestCallbackVerifierAcceptsValidSignature(t *testing.T) {
	v, err := NewCallbackVerifier(map[string]string{"bank": "secret"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	v.now = func() time.Time { return now }
	body := []byte(`{"order_id":"o1"}`)
	timestamp, signature := SignCallback("secret", now, body)
	if err := v.Verify("bank", timestamp, signature, body); err != nil {
		t.Fatal(err)
	}
}

func TestCallbackVerifierRejectsInvalidCredentials(t *testing.T) {
	v, err := NewCallbackVerifier(map[string]string{"bank": "secret"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	v.now = func() time.Time { return now }
	body := []byte(`{"order_id":"o1"}`)
	timestamp, signature := SignCallback("secret", now, body)
	staleTimestamp, staleSignature := SignCallback("secret", now.Add(-10*time.Minute), body)
	cases := []struct{ name, channel, timestamp, signature string }{
		{"missing", "bank", "", ""},
		{"wrong channel", "other", timestamp, signature},
		{"bad signature", "bank", timestamp, strings.Repeat("0", 64)},
		{"stale", "bank", staleTimestamp, staleSignature},
		{"tampered body", "bank", timestamp, signature},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requestBody := body
			if tc.name == "tampered body" {
				requestBody = []byte(`{"order_id":"o2"}`)
			}
			if err := v.Verify(tc.channel, tc.timestamp, tc.signature, requestBody); err == nil {
				t.Fatal("expected callback verification failure")
			}
		})
	}
}
