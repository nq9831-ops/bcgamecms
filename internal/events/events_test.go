package events_test

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"bcgame/internal/events"
	"github.com/jackc/pgx/v5/pgxpool"
)

const eventsDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=events"

func setupEvents(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), eventsDSN)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	t.Cleanup(pool.Close)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `DROP SCHEMA IF EXISTS events CASCADE; CREATE SCHEMA events;`); err != nil {
		t.Fatalf("reset events schema: %v", err)
	}
	sql, err := os.ReadFile("../../db/notify/migrations/001_init.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	if _, err := pool.Exec(ctx, string(sql)); err != nil {
		t.Fatalf("apply migration: %v", err)
	}
	return pool
}

func TestPublishIdempotentAndDefaults(t *testing.T) {
	pool := setupEvents(t)
	pub := events.NewOutboxPublisher(pool)
	ctx := context.Background()
	evt := events.Event{TenantID: "t1", Topic: events.DepositCredited, Key: "evt-1", Payload: []byte(`{"user_id":"u1","amount_minor":100}`)}
	before := time.Now().UTC()
	if err := pub.Publish(ctx, evt); err != nil {
		t.Fatal(err)
	}
	if err := pub.Publish(ctx, evt); err != nil {
		t.Fatalf("duplicate must be a no-op: %v", err)
	}
	var count int
	var occurred time.Time
	var payload string
	if err := pool.QueryRow(ctx, `SELECT count(*), min(occurred_at), min(payload::text) FROM event_outbox`).Scan(&count, &occurred, &payload); err != nil {
		t.Fatal(err)
	}
	var gotPayload, wantPayload any
	_ = json.Unmarshal([]byte(payload), &gotPayload)
	_ = json.Unmarshal(evt.Payload, &wantPayload)
	if count != 1 || occurred.Before(before.Add(-time.Second)) || !reflect.DeepEqual(gotPayload, wantPayload) {
		t.Fatalf("unexpected outbox: count=%d occurred=%v payload=%s", count, occurred, payload)
	}
	if err := pub.Publish(ctx, events.Event{TenantID: "t2", Topic: events.DepositCredited, Key: "evt-1", Payload: evt.Payload}); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM event_outbox`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("tenant isolation: count=%d err=%v", count, err)
	}
}

func TestPublishRejectsInvalidEvents(t *testing.T) {
	pool := setupEvents(t)
	pub := events.NewOutboxPublisher(pool)
	valid := events.Event{TenantID: "t1", Topic: events.DepositCredited, Key: "k", Payload: []byte(`{}`)}
	cases := []events.Event{
		{Topic: valid.Topic, Key: valid.Key, Payload: valid.Payload},
		{TenantID: " ", Topic: valid.Topic, Key: valid.Key, Payload: valid.Payload},
		{TenantID: valid.TenantID, Key: valid.Key, Payload: valid.Payload},
		{TenantID: valid.TenantID, Topic: valid.Topic, Payload: valid.Payload},
		{TenantID: valid.TenantID, Topic: valid.Topic, Key: "k"},
		{TenantID: valid.TenantID, Topic: valid.Topic, Key: "k", Payload: []byte(`null`)},
		{TenantID: valid.TenantID, Topic: valid.Topic, Key: "k", Payload: []byte(`[]`)},
		{TenantID: valid.TenantID, Topic: valid.Topic, Key: "k", Payload: []byte(`{`)},
	}
	for i, evt := range cases {
		if err := pub.Publish(context.Background(), evt); err == nil {
			t.Errorf("case %d: expected validation error", i)
		}
	}
}

func TestPublishInTxRollback(t *testing.T) {
	pool := setupEvents(t)
	pub := events.NewOutboxPublisher(pool)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	evt := events.Event{TenantID: "t1", Topic: events.WithdrawalSettled, Key: "rollback", Payload: []byte(`{}`)}
	if err := pub.PublishInTx(ctx, tx, evt); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM event_outbox`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("rollback left outbox row: count=%d err=%v", count, err)
	}
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := pub.PublishInTx(ctx, tx, evt); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM event_outbox`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("committed outbox: count=%d err=%v", count, err)
	}
	if err := pub.Publish(ctx, evt); err != nil {
		t.Fatalf("duplicate after commit: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM event_outbox`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("duplicate inserted: count=%d err=%v", count, err)
	}
}

func TestPublishErrorsAreWrapped(t *testing.T) {
	pool := setupEvents(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := events.NewOutboxPublisher(pool).Publish(ctx, events.Event{TenantID: "t", Topic: events.KYCApproved, Key: "k", Payload: []byte(`{}`)})
	if err == nil || !strings.Contains(err.Error(), "context canceled") {
		t.Fatalf("expected wrapped cancellation, got %v", err)
	}
	if got := err.Error()[:7]; got != "events:" {
		t.Fatalf("missing events prefix: %v", err)
	}
}
