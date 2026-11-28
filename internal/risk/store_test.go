package risk

import (
	"context"
	"testing"
	"time"
)

func TestRecordEventPersistsRequestAndInjectedTime(t *testing.T) {
	store, pool := setupRisk(t)
	now := time.Date(2026, 11, 28, 12, 30, 0, 0, time.FixedZone("UTC+8", 8*60*60))
	store = NewStore(pool, WithClock(newFakeClock(now)))
	req := validRequest()

	if err := store.RecordEvent(context.Background(), req); err != nil {
		t.Fatalf("record event: %v", err)
	}

	var got Request
	var occurredAt time.Time
	if err := pool.QueryRow(context.Background(), `
		SELECT tenant_id, user_id, ip, device_id, scene, amount_minor, currency, occurred_at
		FROM risk_events`).Scan(
		&got.TenantID, &got.UserID, &got.IP, &got.DeviceID, &got.Scene, &got.AmountMinor, &got.Currency, &occurredAt,
	); err != nil {
		t.Fatalf("read event: %v", err)
	}
	if got != req {
		t.Fatalf("stored request = %+v, want %+v", got, req)
	}
	if want := now.UTC(); !occurredAt.Equal(want) {
		t.Fatalf("occurred_at = %v, want %v", occurredAt, want)
	}
}

func TestRecordEventRejectsInvalidRequestsWithoutWriting(t *testing.T) {
	store, pool := setupRisk(t)
	tests := []struct {
		name   string
		mutate func(*Request)
	}{
		{name: "missing tenant", mutate: func(r *Request) { r.TenantID = "" }},
		{name: "missing user", mutate: func(r *Request) { r.UserID = "" }},
		{name: "missing currency", mutate: func(r *Request) { r.Currency = "" }},
		{name: "zero amount", mutate: func(r *Request) { r.AmountMinor = 0 }},
		{name: "negative amount", mutate: func(r *Request) { r.AmountMinor = -1 }},
		{name: "unknown scene", mutate: func(r *Request) { r.Scene = "login" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := validRequest()
			tt.mutate(&req)
			if err := store.RecordEvent(context.Background(), req); err == nil {
				t.Fatal("RecordEvent succeeded, want validation error")
			}
			var count int
			if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM risk_events").Scan(&count); err != nil {
				t.Fatalf("count events: %v", err)
			}
			if count != 0 {
				t.Fatalf("event count = %d, want 0", count)
			}
		})
	}
}

func TestRecordEventAllowsMissingNetworkIdentifiers(t *testing.T) {
	store, _ := setupRisk(t)
	req := validRequest()
	req.IP = ""
	req.DeviceID = ""
	if err := store.RecordEvent(context.Background(), req); err != nil {
		t.Fatalf("record event without IP/device: %v", err)
	}
}

func TestRecordEventReturnsDatabaseError(t *testing.T) {
	store, pool := setupRisk(t)
	pool.Close()
	if err := store.RecordEvent(context.Background(), validRequest()); err == nil {
		t.Fatal("RecordEvent succeeded with closed pool")
	}
}
