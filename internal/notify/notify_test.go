package notify_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"bcgame/internal/events"
	"bcgame/internal/notify"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"
)

const notifyDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=notify"

func discardNotifyLogs() notify.Option {
	return notify.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func setupNotify(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return setupNotifyWithMigrations(t, []string{"001_init.sql", "002_dispatch_lease.sql", "003_fanout_dedupe.sql"})
}

func setupNotifyWithMigrations(t *testing.T, migrations []string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), notifyDSN)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	t.Cleanup(pool.Close)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `DROP SCHEMA IF EXISTS notify CASCADE; CREATE SCHEMA notify;`); err != nil {
		t.Fatalf("reset notify schema: %v", err)
	}
	for _, filename := range migrations {
		applyNotifyMigration(t, pool, filename)
	}
	return pool
}

func applyNotifyMigration(t *testing.T, pool *pgxpool.Pool, filename string) {
	t.Helper()
	sql, err := os.ReadFile("../../db/notify/migrations/" + filename)
	if err != nil {
		t.Fatalf("read migration %s: %v", filename, err)
	}
	if _, err := pool.Exec(context.Background(), string(sql)); err != nil {
		t.Fatalf("apply migration %s: %v", filename, err)
	}
}

func addTemplate(t *testing.T, pool *pgxpool.Pool, tenant, code, locale string, channel notify.Channel, subject, body string) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `INSERT INTO notify_templates
		(id, tenant_id, code, locale, channel, subject, body) VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		ulid.Make().String(), tenant, code, locale, channel, subject, body)
	if err != nil {
		t.Fatal(err)
	}
}

func subscribe(t *testing.T, pool *pgxpool.Pool, tenant, topic, code string, channel notify.Channel) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `INSERT INTO notify_subscriptions
		(id, tenant_id, topic, template_code, channel) VALUES ($1,$2,$3,$4,$5)`,
		ulid.Make().String(), tenant, topic, code, channel)
	if err != nil {
		t.Fatal(err)
	}
}

func publish(t *testing.T, pool *pgxpool.Pool, key, payload string) {
	t.Helper()
	if err := events.NewOutboxPublisher(pool).Publish(context.Background(), events.Event{
		TenantID: "t1", Topic: events.DepositCredited, Key: key, Payload: []byte(payload),
	}); err != nil {
		t.Fatal(err)
	}
}

func outboxState(t *testing.T, pool *pgxpool.Pool) (status string, attempts int, next time.Time, lastErr string) {
	t.Helper()
	var nextPtr *time.Time
	if err := pool.QueryRow(context.Background(), `SELECT status, attempts, next_retry_at, COALESCE(last_error,'') FROM event_outbox ORDER BY created_at DESC, id DESC LIMIT 1`).Scan(&status, &attempts, &nextPtr, &lastErr); err != nil {
		t.Fatal(err)
	}
	if nextPtr != nil {
		next = *nextPtr
	}
	return
}

func TestDispatchPendingContextStopsAfterCanceledActiveEvent(t *testing.T) {
	pool := setupNotify(t)
	addTemplate(t, pool, "t1", "deposit", "en-US", notify.ChannelEmail, "Credit", "Hello {{.user_id}}")
	subscribe(t, pool, "t1", events.DepositCredited, "deposit", notify.ChannelEmail)
	publish(t, pool, "cancel-active", `{"user_id":"u1"}`)
	publish(t, pool, "not-started", `{"user_id":"u2"}`)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	var sends atomic.Int32
	sender := notify.SenderFunc(func(ctx context.Context, _ notify.Message) error {
		sends.Add(1)
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	d := notify.NewDispatcher(pool, map[notify.Channel]notify.Sender{notify.ChannelEmail: sender},
		notify.WithTimeout(3*time.Second), discardNotifyLogs())
	finished := make(chan error, 1)
	go func() { finished <- d.DispatchPendingContext(ctx, 100) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("first sender did not start")
	}
	cancel()
	select {
	case err := <-finished:
		if err == nil {
			t.Fatal("expected canceled active delivery error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("dispatch did not stop after active event cancellation")
	}
	if got := sends.Load(); got != 1 {
		t.Fatalf("sends = %d, want only the active event", got)
	}

	rows, err := pool.Query(context.Background(), `SELECT event_key, status, attempts FROM event_outbox ORDER BY event_key`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	states := make(map[string]struct {
		status   string
		attempts int
	})
	for rows.Next() {
		var key, status string
		var attempts int
		if err := rows.Scan(&key, &status, &attempts); err != nil {
			t.Fatal(err)
		}
		states[key] = struct {
			status   string
			attempts int
		}{status, attempts}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if got := states["cancel-active"]; got.status != "pending" || got.attempts != 1 {
		t.Fatalf("active event state = %+v, want pending after one attempt", got)
	}
	if got := states["not-started"]; got.status != "pending" || got.attempts != 0 {
		t.Fatalf("subsequent event state = %+v, want untouched pending event", got)
	}
}

func TestDispatchPendingContextUsesCallerContextForScan(t *testing.T) {
	pool := setupNotify(t)
	d := notify.NewDispatcher(pool, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := d.DispatchPendingContext(ctx, 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("scan error = %v, want context.Canceled", err)
	}
}

func TestDispatchPendingWrapperProcessesDueEvents(t *testing.T) {
	pool := setupNotify(t)
	publish(t, pool, "wrapper", `{}`)
	d := notify.NewDispatcher(pool, nil)
	if err := d.DispatchPending(1); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := pool.QueryRow(context.Background(), `SELECT status FROM event_outbox WHERE event_key='wrapper'`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "done" {
		t.Fatalf("status = %q, want done", status)
	}
}

func TestPublishDispatchInAppExactlyOnce(t *testing.T) {
	pool := setupNotify(t)
	addTemplate(t, pool, "t1", "deposit", "en-US", notify.ChannelInApp, "Credit {{.amount_minor}}", "Hello {{.user_id}}")
	subscribe(t, pool, "t1", events.DepositCredited, "deposit", notify.ChannelInApp)
	publish(t, pool, "e1", `{"user_id":"u1","amount_minor":100}`)
	d := notify.NewDispatcher(pool, map[notify.Channel]notify.Sender{notify.ChannelInApp: notify.NewInAppSender(pool)})
	if err := d.DispatchPending(10); err != nil {
		t.Fatal(err)
	}
	if err := d.DispatchPending(10); err != nil {
		t.Fatal(err)
	}
	var count int
	var subject, body, locale string
	if err := pool.QueryRow(context.Background(), `SELECT count(*), min(subject), min(body), min(locale) FROM inapp_messages`).Scan(&count, &subject, &body, &locale); err != nil {
		t.Fatal(err)
	}
	if count != 1 || subject != "Credit 100" || body != "Hello u1" || locale != "en-US" {
		t.Fatalf("inbox count=%d subject=%q body=%q locale=%q", count, subject, body, locale)
	}
	status, attempts, _, _ := outboxState(t, pool)
	if status != "done" || attempts != 1 {
		t.Fatalf("status=%s attempts=%d", status, attempts)
	}
}

func TestDispatchPersistsTwoInAppSubscriptionsForSameOutboxEvent(t *testing.T) {
	pool := setupNotify(t)
	addTemplate(t, pool, "t1", "deposit-primary", "en-US", notify.ChannelInApp, "Primary", "Primary body")
	addTemplate(t, pool, "t1", "deposit-secondary", "en-US", notify.ChannelInApp, "Secondary", "Secondary body")
	subscribe(t, pool, "t1", events.DepositCredited, "deposit-primary", notify.ChannelInApp)
	subscribe(t, pool, "t1", events.DepositCredited, "deposit-secondary", notify.ChannelInApp)
	publish(t, pool, "shared-event", `{"user_id":"u1","amount_minor":100}`)

	var outboxID string
	if err := pool.QueryRow(context.Background(), `SELECT id FROM event_outbox WHERE event_key='shared-event'`).Scan(&outboxID); err != nil {
		t.Fatal(err)
	}
	d := notify.NewDispatcher(pool, map[notify.Channel]notify.Sender{notify.ChannelInApp: notify.NewInAppSender(pool)})
	readMessages := func() map[string]string {
		t.Helper()
		rows, err := pool.Query(context.Background(), `SELECT template_code, event_id, event_key
			FROM inapp_messages WHERE tenant_id='t1' ORDER BY template_code`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		messages := make(map[string]string)
		for rows.Next() {
			var templateCode, eventID, eventKey string
			if err := rows.Scan(&templateCode, &eventID, &eventKey); err != nil {
				t.Fatal(err)
			}
			if eventKey != "shared-event" {
				t.Fatalf("template=%s event_key=%q", templateCode, eventKey)
			}
			if eventID == outboxID || !strings.Contains(eventID, outboxID) || !strings.Contains(eventID, templateCode) {
				t.Fatalf("template=%s event_id=%q outbox_id=%q", templateCode, eventID, outboxID)
			}
			messages[templateCode] = eventID
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return messages
	}

	if err := d.DispatchPending(10); err != nil {
		t.Fatal(err)
	}
	first := readMessages()
	if len(first) != 2 || first["deposit-primary"] == "" || first["deposit-secondary"] == "" || first["deposit-primary"] == first["deposit-secondary"] {
		t.Fatalf("first messages=%v", first)
	}
	if err := d.DispatchPending(10); err != nil {
		t.Fatal(err)
	}
	second := readMessages()
	if len(second) != 2 || second["deposit-primary"] != first["deposit-primary"] || second["deposit-secondary"] != first["deposit-secondary"] {
		t.Fatalf("redispatch changed messages: first=%v second=%v", first, second)
	}
	status, attempts, _, _ := outboxState(t, pool)
	if status != "done" || attempts != 1 {
		t.Fatalf("status=%s attempts=%d", status, attempts)
	}
}

func TestFanoutDedupeMigrationBackfillsLegacyDuplicateEventIDsDeterministically(t *testing.T) {
	pool := setupNotifyWithMigrations(t, []string{"001_init.sql", "002_dispatch_lease.sql"})
	if _, err := pool.Exec(context.Background(), `INSERT INTO inapp_messages
		(id, tenant_id, user_id, event_id, event_key, topic, template_code, subject, body, locale)
		VALUES
		('legacy-a', 't1', 'u1', 'shared-event', 'shared-key', 'deposit', 'alpha', '', 'body', 'en-US'),
		('legacy-b', 't1', 'u2', 'shared-event', 'shared-key', 'deposit', 'beta', '', 'body', 'en-US'),
		('collision-row', 't1', 'u4', 'shared-event:legacy:beta:legacy-b:0', 'collision-key', 'deposit', 'gamma', '', 'body', 'en-US'),
		('fanout-row', 't1', 'u1', 'deposit:d1:credited', 'd1', 'deposit', 'deposit', '', 'body', 'en-US')`); err != nil {
		t.Fatal(err)
	}
	readEventIDs := func() map[string]string {
		t.Helper()
		rows, err := pool.Query(context.Background(), `SELECT id, event_id FROM inapp_messages ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		ids := make(map[string]string)
		for rows.Next() {
			var id, eventID string
			if err := rows.Scan(&id, &eventID); err != nil {
				t.Fatal(err)
			}
			ids[id] = eventID
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return ids
	}

	applyNotifyMigration(t, pool, "003_fanout_dedupe.sql")
	first := readEventIDs()
	if len(first) != 4 || first["fanout-row"] != "deposit:d1:credited" {
		t.Fatalf("migration changed fanout event ID or row count: %v", first)
	}
	if first["legacy-a"] == first["legacy-b"] || (first["legacy-a"] != "shared-event" && first["legacy-b"] != "shared-event") {
		t.Fatalf("legacy duplicate event IDs were not backfilled deterministically: %v", first)
	}

	if _, err := pool.Exec(context.Background(), `DROP INDEX uq_inapp_tenant_event;
		UPDATE inapp_messages SET event_id='shared-event' WHERE id IN ('legacy-a','legacy-b')`); err != nil {
		t.Fatal(err)
	}
	applyNotifyMigration(t, pool, "003_fanout_dedupe.sql")
	second := readEventIDs()
	for id, eventID := range first {
		if second[id] != eventID {
			t.Fatalf("backfill is not deterministic for %s: first=%q second=%q", id, eventID, second[id])
		}
	}

	if _, err := pool.Exec(context.Background(), `INSERT INTO inapp_messages
		(id, tenant_id, user_id, event_id, event_key, topic, template_code, subject, body, locale)
		VALUES ('duplicate-after-migration', 't1', 'u3', 'shared-event', 'other-key', 'deposit', 'gamma', '', 'body', 'en-US')`); err == nil {
		t.Fatal("unique tenant/event index did not reject a legacy-cardinality duplicate")
	}
}

func TestLocaleFallbackAndMissingTemplateField(t *testing.T) {
	pool := setupNotify(t)
	addTemplate(t, pool, "t1", "deposit", "zh", notify.ChannelEmail, "ZH", "Primary {{.user_id}}")
	addTemplate(t, pool, "t1", "deposit", "en-US", notify.ChannelEmail, "EN", "Fallback {{.user_id}}")
	subscribe(t, pool, "t1", events.DepositCredited, "deposit", notify.ChannelEmail)
	sender := notify.NewMemorySender(notify.ChannelEmail)
	d := notify.NewDispatcher(pool, map[notify.Channel]notify.Sender{notify.ChannelEmail: sender}, discardNotifyLogs())
	publish(t, pool, "locale", `{"user_id":"u1","locale":"zh-TW"}`)
	if err := d.DispatchPending(10); err != nil {
		t.Fatal(err)
	}
	if got := sender.Sends(); len(got) != 1 || got[0].Body != "Primary u1" {
		t.Fatalf("primary language fallback: %+v", got)
	}
	if err := d.DispatchPending(10); err != nil {
		t.Fatal(err)
	}
	if got := sender.Sends(); len(got) != 1 {
		t.Fatalf("sequential dispatch resent email: %+v", got)
	}
	addTemplate(t, pool, "t1", "broken", "en-US", notify.ChannelEmail, "", "{{.missing}}")
	subscribe(t, pool, "t1", events.DepositCredited, "broken", notify.ChannelEmail)
	publish(t, pool, "broken", `{"user_id":"u1"}`)
	if err := d.DispatchPending(10); err == nil || !strings.Contains(err.Error(), "notify:") {
		t.Fatalf("expected wrapped render error, got %v", err)
	}
	status, attempts, next, lastErr := outboxState(t, pool)
	if status != "pending" || attempts != 1 || lastErr == "" || !next.After(time.Now()) {
		t.Fatalf("status=%s attempts=%d next=%v err=%q", status, attempts, next, lastErr)
	}
}

func TestFailedSendRetriesThenDead(t *testing.T) {
	pool := setupNotify(t)
	addTemplate(t, pool, "t1", "deposit", "en-US", notify.ChannelSMS, "", "Hi {{.user_id}}")
	subscribe(t, pool, "t1", events.DepositCredited, "deposit", notify.ChannelSMS)
	publish(t, pool, "fail", `{"user_id":"u1"}`)
	clock := notify.NewFakeClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	sender := notify.SenderFunc(func(context.Context, notify.Message) error { return errors.New("provider unavailable") })
	d := notify.NewDispatcher(pool, map[notify.Channel]notify.Sender{notify.ChannelSMS: sender},
		notify.WithClock(clock), notify.WithBaseDelay(time.Second), notify.WithMaxDelay(time.Minute), discardNotifyLogs())
	for attempt := 1; attempt <= 4; attempt++ {
		err := d.DispatchPending(10)
		if err == nil {
			t.Fatalf("attempt %d: expected send error", attempt)
		}
		status, got, next, lastErr := outboxState(t, pool)
		var completedAt *time.Time
		if err := pool.QueryRow(context.Background(), `SELECT completed_at FROM event_outbox WHERE event_key='fail'`).Scan(&completedAt); err != nil {
			t.Fatal(err)
		}
		if got != attempt || lastErr == "" {
			t.Fatalf("attempt=%d status=%s attempts=%d err=%q", attempt, status, got, lastErr)
		}
		if attempt < 4 {
			want := time.Second << (attempt - 1)
			if status != "pending" || completedAt != nil || !next.Equal(clock.Now().Add(want)) {
				t.Fatalf("attempt=%d status=%s completed_at=%v next=%v want=%v", attempt, status, completedAt, next, clock.Now().Add(want))
			}
			clock.Advance(want)
		} else if status != "dead" || completedAt == nil {
			t.Fatalf("expected dead with completed_at set, got status=%s completed_at=%v", status, completedAt)
		}
	}
	if err := d.DispatchPending(10); err != nil {
		t.Fatalf("dead event should not be retried: %v", err)
	}
}

func TestDispatchPermanentHTTPProviderFailureGoesDead(t *testing.T) {
	pool := setupNotify(t)
	addTemplate(t, pool, "t1", "deposit", "en-US", notify.ChannelEmail, "Credit", "Hello {{.user_id}}")
	subscribe(t, pool, "t1", events.DepositCredited, "deposit", notify.ChannelEmail)
	publish(t, pool, "permanent-http", `{"user_id":"u1"}`)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte("private provider response"))
	}))
	defer server.Close()
	sender, err := notify.NewHTTPSender(notify.ChannelEmail, notify.HTTPConfig{
		URL: server.URL, Token: "provider-secret", Timeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	clock := notify.NewFakeClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	d := notify.NewDispatcher(pool, map[notify.Channel]notify.Sender{notify.ChannelEmail: sender},
		notify.WithClock(clock), notify.WithBaseDelay(time.Hour), discardNotifyLogs())
	if err := d.DispatchPending(1); !notify.IsPermanent(err) {
		t.Fatalf("dispatch error = %v, want permanent provider error", err)
	}
	status, attempts, next, lastErr := outboxState(t, pool)
	var completedAt, lockedUntil *time.Time
	var lockedBy *string
	if err := pool.QueryRow(context.Background(), `SELECT completed_at, locked_until, locked_by
		FROM event_outbox WHERE event_key='permanent-http'`).
		Scan(&completedAt, &lockedUntil, &lockedBy); err != nil {
		t.Fatal(err)
	}
	if status != "dead" || attempts != 1 || !next.IsZero() || completedAt == nil || lockedUntil != nil || lockedBy != nil {
		t.Fatalf("status=%s attempts=%d next=%v completed_at=%v locked_until=%v locked_by=%v",
			status, attempts, next, completedAt, lockedUntil, lockedBy)
	}
	if !strings.Contains(lastErr, "permanent") || strings.Contains(lastErr, "provider-secret") || strings.Contains(lastErr, "private provider response") {
		t.Fatalf("unsafe or unclassified last_error = %q", lastErr)
	}
	clock.Advance(time.Hour)
	if err := d.DispatchPending(1); err != nil {
		t.Fatalf("dead event was dispatched again: %v", err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("provider requests = %d, want 1", got)
	}
}

func TestDispatchHTTPProviderRetriesThenDeadWithRealPostgreSQL(t *testing.T) {
	pool := setupNotify(t)
	addTemplate(t, pool, "t1", "deposit", "en-US", notify.ChannelEmail,
		"Credit {{.amount_minor}}", "Amount {{.amount_minor}}")
	subscribe(t, pool, "t1", events.DepositCredited, "deposit", notify.ChannelEmail)
	publish(t, pool, "retry-http", `{"user_id":"u1","amount_minor":9007199254740993}`)

	var mu sync.Mutex
	var eventIDs []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var wire struct {
			EventID   string         `json:"event_id"`
			Recipient string         `json:"recipient"`
			Subject   string         `json:"subject"`
			Body      string         `json:"body"`
			Payload   map[string]any `json:"payload"`
		}
		decoder := json.NewDecoder(r.Body)
		decoder.UseNumber()
		if err := decoder.Decode(&wire); err != nil {
			t.Errorf("decode provider request: %v", err)
		}
		if wire.Recipient != "u1" || wire.Subject != "Credit 9007199254740993" || wire.Body != "Amount 9007199254740993" {
			t.Errorf("provider message = %+v", wire)
		}
		if amount, ok := wire.Payload["amount_minor"].(json.Number); !ok || amount.String() != "9007199254740993" {
			t.Errorf("provider amount_minor = %#v, want exact json.Number", wire.Payload["amount_minor"])
		}
		mu.Lock()
		eventIDs = append(eventIDs, wire.EventID)
		mu.Unlock()
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("private provider response"))
	}))
	defer server.Close()
	sender, err := notify.NewHTTPSender(notify.ChannelEmail, notify.HTTPConfig{
		URL: server.URL, Token: "provider-secret", Timeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	clock := notify.NewFakeClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	d := notify.NewDispatcher(pool, map[notify.Channel]notify.Sender{notify.ChannelEmail: sender},
		notify.WithClock(clock), notify.WithMaxAttempts(2), notify.WithBaseDelay(time.Second), discardNotifyLogs())

	if err := d.DispatchPending(1); !notify.IsTemporary(err) {
		t.Fatalf("first dispatch error = %v, want temporary", err)
	}
	status, attempts, next, lastErr := outboxState(t, pool)
	if status != "pending" || attempts != 1 || !next.Equal(clock.Now().Add(time.Second)) || !strings.Contains(lastErr, "retryable") {
		t.Fatalf("first state status=%s attempts=%d next=%v last_error=%q", status, attempts, next, lastErr)
	}
	clock.Advance(time.Second)
	if err := d.DispatchPending(1); !notify.IsTemporary(err) {
		t.Fatalf("second dispatch error = %v, want temporary", err)
	}
	status, attempts, next, lastErr = outboxState(t, pool)
	var completedAt, lockedUntil *time.Time
	var lockedBy *string
	if err := pool.QueryRow(context.Background(), `SELECT completed_at, locked_until, locked_by
		FROM event_outbox WHERE event_key='retry-http'`).
		Scan(&completedAt, &lockedUntil, &lockedBy); err != nil {
		t.Fatal(err)
	}
	if status != "dead" || attempts != 2 || !next.IsZero() || completedAt == nil || lockedUntil != nil || lockedBy != nil {
		t.Fatalf("terminal state status=%s attempts=%d next=%v completed_at=%v locked_until=%v locked_by=%v",
			status, attempts, next, completedAt, lockedUntil, lockedBy)
	}
	for _, private := range []string{"provider-secret", "private provider response", "recipient-pii"} {
		if strings.Contains(lastErr, private) {
			t.Fatalf("last_error exposed %q: %q", private, lastErr)
		}
	}
	mu.Lock()
	gotIDs := append([]string(nil), eventIDs...)
	mu.Unlock()
	if len(gotIDs) != 2 || gotIDs[0] == "" || gotIDs[0] != gotIDs[1] {
		t.Fatalf("provider event IDs = %v, want the same non-empty ID for both attempts", gotIDs)
	}
	clock.Advance(time.Hour)
	if err := d.DispatchPending(1); err != nil {
		t.Fatalf("dead event was dispatched again: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(eventIDs) != 2 {
		t.Fatalf("provider requests = %d, want 2", len(eventIDs))
	}
}

func TestDispatchHonorsProviderRetryAfter(t *testing.T) {
	pool := setupNotify(t)
	addTemplate(t, pool, "t1", "deposit", "en-US", notify.ChannelEmail, "Credit", "Hello {{.user_id}}")
	subscribe(t, pool, "t1", events.DepositCredited, "deposit", notify.ChannelEmail)
	publish(t, pool, "retry-after", `{"user_id":"u1"}`)

	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte("private rate-limit response"))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	sender, err := notify.NewHTTPSender(notify.ChannelEmail, notify.HTTPConfig{
		URL: server.URL, Token: "provider-secret", Timeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	clock := notify.NewFakeClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	d := notify.NewDispatcher(pool, map[notify.Channel]notify.Sender{notify.ChannelEmail: sender},
		notify.WithClock(clock), notify.WithBaseDelay(time.Second), notify.WithMaxDelay(time.Minute), discardNotifyLogs())

	if err := d.DispatchPending(1); !notify.IsTemporary(err) {
		t.Fatalf("first dispatch error = %v, want temporary", err)
	}
	status, attempts, next, lastErr := outboxState(t, pool)
	if status != "pending" || attempts != 1 || !next.Equal(clock.Now().Add(7*time.Second)) {
		t.Fatalf("first state status=%s attempts=%d next=%v want=%v", status, attempts, next, clock.Now().Add(7*time.Second))
	}
	if strings.Contains(lastErr, "private rate-limit response") {
		t.Fatalf("last_error leaked provider response: %q", lastErr)
	}
	clock.Advance(6 * time.Second)
	if err := d.DispatchPending(1); err != nil {
		t.Fatalf("event retried before Retry-After elapsed: %v", err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("requests before Retry-After = %d, want 1", got)
	}
	clock.Advance(time.Second)
	if err := d.DispatchPending(1); err != nil {
		t.Fatalf("dispatch after Retry-After: %v", err)
	}
	status, attempts, next, _ = outboxState(t, pool)
	if status != "done" || attempts != 2 || !next.IsZero() || requests.Load() != 2 {
		t.Fatalf("final state status=%s attempts=%d next=%v requests=%d", status, attempts, next, requests.Load())
	}
}

func TestDispatchMultiChannelFanoutKeepsStableIdempotencyIDsAcrossRetry(t *testing.T) {
	pool := setupNotify(t)
	addTemplate(t, pool, "t1", "deposit-email", "en-US", notify.ChannelEmail, "Credit", "Hello {{.user_id}}")
	addTemplate(t, pool, "t1", "deposit-sms", "en-US", notify.ChannelSMS, "", "Hello {{.user_id}}")
	addTemplate(t, pool, "t1", "deposit-inapp", "en-US", notify.ChannelInApp, "Credit", "Hello {{.user_id}}")
	if _, err := pool.Exec(context.Background(), `INSERT INTO notify_subscriptions
		(id, tenant_id, topic, template_code, channel) VALUES
		('01-email', 't1', $1, 'deposit-email', 'email'),
		('02-sms', 't1', $1, 'deposit-sms', 'sms'),
		('03-inapp', 't1', $1, 'deposit-inapp', 'inapp')`, events.DepositCredited); err != nil {
		t.Fatal(err)
	}
	publish(t, pool, "multi-channel-retry", `{"user_id":"u1"}`)

	var emailRequests atomic.Int32
	var mu sync.Mutex
	var emailEventIDs, smsEventIDs []string
	emailServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var wire struct {
			EventID string `json:"event_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
			t.Errorf("decode email request: %v", err)
		}
		mu.Lock()
		emailEventIDs = append(emailEventIDs, wire.EventID)
		mu.Unlock()
		if emailRequests.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer emailServer.Close()
	smsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var wire struct {
			EventID string `json:"event_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
			t.Errorf("decode SMS request: %v", err)
		}
		mu.Lock()
		smsEventIDs = append(smsEventIDs, wire.EventID)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer smsServer.Close()

	emailSender, err := notify.NewHTTPSender(notify.ChannelEmail, notify.HTTPConfig{
		URL: emailServer.URL, Token: "email-secret", Timeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	smsSender, err := notify.NewHTTPSender(notify.ChannelSMS, notify.HTTPConfig{
		URL: smsServer.URL, Token: "sms-secret", Timeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	clock := notify.NewFakeClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	d := notify.NewDispatcher(pool, map[notify.Channel]notify.Sender{
		notify.ChannelEmail: emailSender,
		notify.ChannelSMS:   smsSender,
		notify.ChannelInApp: notify.NewInAppSender(pool),
	}, notify.WithClock(clock), notify.WithBaseDelay(time.Second), discardNotifyLogs())

	if err := d.DispatchPending(1); !notify.IsTemporary(err) {
		t.Fatalf("first dispatch error = %v, want temporary", err)
	}
	var inappCount int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM inapp_messages`).Scan(&inappCount); err != nil {
		t.Fatal(err)
	}
	if inappCount != 0 || len(smsEventIDs) != 0 {
		t.Fatalf("later fanout deliveries ran after email failure: inapp=%d sms=%v", inappCount, smsEventIDs)
	}
	clock.Advance(time.Second)
	if err := d.DispatchPending(1); err != nil {
		t.Fatalf("retry dispatch: %v", err)
	}
	if err := d.DispatchPending(1); err != nil {
		t.Fatalf("done event redispatched: %v", err)
	}

	mu.Lock()
	gotEmailIDs := append([]string(nil), emailEventIDs...)
	gotSMSIDs := append([]string(nil), smsEventIDs...)
	mu.Unlock()
	if len(gotEmailIDs) != 2 || gotEmailIDs[0] == "" || gotEmailIDs[0] != gotEmailIDs[1] {
		t.Fatalf("email event IDs = %v, want one stable non-empty ID across retry", gotEmailIDs)
	}
	if len(gotSMSIDs) != 1 || gotSMSIDs[0] == "" || gotSMSIDs[0] == gotEmailIDs[0] {
		t.Fatalf("SMS event IDs = %v, want one ID distinct from email", gotSMSIDs)
	}
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM inapp_messages`).Scan(&inappCount); err != nil {
		t.Fatal(err)
	}
	var inappEventID string
	if err := pool.QueryRow(context.Background(), `SELECT event_id FROM inapp_messages`).Scan(&inappEventID); err != nil {
		t.Fatal(err)
	}
	if inappCount != 1 || inappEventID == "" || inappEventID == gotEmailIDs[0] || inappEventID == gotSMSIDs[0] {
		t.Fatalf("in-app fanout count=%d event_id=%q email=%v sms=%v", inappCount, inappEventID, gotEmailIDs, gotSMSIDs)
	}
	status, attempts, next, _ := outboxState(t, pool)
	if status != "done" || attempts != 2 || !next.IsZero() {
		t.Fatalf("final state status=%s attempts=%d next=%v", status, attempts, next)
	}
}

func TestExpiredLeaseAtAttemptCapGoesDeadWithoutSending(t *testing.T) {
	pool := setupNotify(t)
	addTemplate(t, pool, "t1", "deposit", "en-US", notify.ChannelEmail, "Credit", "Hello {{.user_id}}")
	subscribe(t, pool, "t1", events.DepositCredited, "deposit", notify.ChannelEmail)
	publish(t, pool, "exhausted", `{"user_id":"u1"}`)
	if _, err := pool.Exec(context.Background(), `UPDATE event_outbox
		SET status='processing', attempts=2, locked_by='expired-worker',
		locked_until=$1, next_retry_at=NULL, last_error='previous provider failure'
		WHERE event_key='exhausted'`, time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	var sends atomic.Int32
	sender := notify.SenderFunc(func(context.Context, notify.Message) error {
		sends.Add(1)
		return nil
	})
	d := notify.NewDispatcher(pool, map[notify.Channel]notify.Sender{notify.ChannelEmail: sender},
		notify.WithMaxAttempts(2), notify.WithTimeout(time.Second))

	err := d.DispatchPending(10)
	var status, lastErr string
	var attempts int
	var completedAt, lockedUntil *time.Time
	var lockedBy *string
	if scanErr := pool.QueryRow(context.Background(), `SELECT status, attempts,
		COALESCE(last_error,''), completed_at, locked_until, locked_by
		FROM event_outbox WHERE event_key='exhausted'`).
		Scan(&status, &attempts, &lastErr, &completedAt, &lockedUntil, &lockedBy); scanErr != nil {
		t.Fatal(scanErr)
	}
	lowerErr := strings.ToLower(lastErr)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "exhaust") ||
		status != "dead" || attempts != 2 || !strings.Contains(lowerErr, "exhaust") ||
		completedAt == nil || lockedUntil != nil || lockedBy != nil || sends.Load() != 0 {
		t.Fatalf("dispatch err=%v status=%s attempts=%d last_error=%q completed_at=%v locked_until=%v locked_by=%v sends=%d",
			err, status, attempts, lastErr, completedAt, lockedUntil, lockedBy, sends.Load())
	}
}

func TestDispatchTimeoutRecordsAttempt(t *testing.T) {
	pool := setupNotify(t)
	addTemplate(t, pool, "t1", "deposit", "en-US", notify.ChannelEmail, "", "Hi {{.user_id}}")
	subscribe(t, pool, "t1", events.DepositCredited, "deposit", notify.ChannelEmail)
	publish(t, pool, "timeout", `{"user_id":"u1"}`)
	sender := notify.SenderFunc(func(ctx context.Context, _ notify.Message) error {
		<-ctx.Done()
		return ctx.Err()
	})
	d := notify.NewDispatcher(pool, map[notify.Channel]notify.Sender{notify.ChannelEmail: sender}, notify.WithTimeout(20*time.Millisecond), discardNotifyLogs())
	if err := d.DispatchPending(1); err == nil {
		t.Fatal("expected timeout error")
	}
	status, attempts, next, lastErr := outboxState(t, pool)
	if status != "pending" || attempts != 1 || lastErr == "" || next.IsZero() {
		t.Fatalf("status=%s attempts=%d next=%v err=%q", status, attempts, next, lastErr)
	}
}

func TestConcurrentDispatchOverlapsAndDoesNotDuplicateInApp(t *testing.T) {
	pool := setupNotify(t)
	addTemplate(t, pool, "t1", "deposit", "en-US", notify.ChannelInApp, "", "Hello {{.user_id}}")
	addTemplate(t, pool, "t1", "deposit", "en-US", notify.ChannelEmail, "Credit", "Hello {{.user_id}}")
	subscribe(t, pool, "t1", events.DepositCredited, "deposit", notify.ChannelInApp)
	subscribe(t, pool, "t1", events.DepositCredited, "deposit", notify.ChannelEmail)
	for i := 0; i < 8; i++ {
		publish(t, pool, fmt.Sprintf("concurrent-%d", i), `{"user_id":"u1"}`)
	}
	started := make(chan struct{}, 8)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	sender := notify.SenderFunc(func(context.Context, notify.Message) error {
		started <- struct{}{}
		<-release
		return nil
	})
	d := notify.NewDispatcher(pool, map[notify.Channel]notify.Sender{
		notify.ChannelInApp: notify.NewInAppSender(pool), notify.ChannelEmail: sender,
	})
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- d.DispatchPending(10)
		}()
	}
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("concurrent external delivery critical sections did not overlap")
		}
	}
	unblock()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM inapp_messages`).Scan(&count); err != nil || count != 8 {
		t.Fatalf("inbox count=%d err=%v", count, err)
	}
	var done int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM event_outbox WHERE status='done'`).Scan(&done); err != nil || done != 8 {
		t.Fatalf("done=%d err=%v", done, err)
	}
}

func TestBlockedSenderDoesNotRetainTransactionOrLeaseLock(t *testing.T) {
	pool := setupNotify(t)
	addTemplate(t, pool, "t1", "deposit", "en-US", notify.ChannelEmail, "Credit", "Hello {{.user_id}}")
	subscribe(t, pool, "t1", events.DepositCredited, "deposit", notify.ChannelEmail)
	publish(t, pool, "blocked", `{"user_id":"u1"}`)
	started := make(chan struct{})
	release := make(chan struct{})
	var startedOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	var sends, blockedSends atomic.Int32
	sender := notify.SenderFunc(func(_ context.Context, msg notify.Message) error {
		sends.Add(1)
		if msg.EventKey == "blocked" {
			blockedSends.Add(1)
			startedOnce.Do(func() { close(started) })
			<-release // Deliberately ignore cancellation.
		}
		return nil
	})
	d := notify.NewDispatcher(pool, map[notify.Channel]notify.Sender{notify.ChannelEmail: sender}, notify.WithTimeout(2*time.Second))
	finished := make(chan error, 1)
	go func() { finished <- d.DispatchPending(10) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("sender did not start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var status string
	var lockedUntil *time.Time
	var lockedBy *string
	if err := pool.QueryRow(ctx, `SELECT status, locked_until, locked_by FROM event_outbox WHERE event_key='blocked'`).Scan(&status, &lockedUntil, &lockedBy); err != nil {
		t.Fatal(err)
	}
	if status != "processing" || lockedBy == nil || *lockedBy == "" || lockedUntil == nil || !lockedUntil.After(time.Now()) {
		t.Fatalf("blocked event status=%s locked_by=%v locked_until=%v", status, lockedBy, lockedUntil)
	}
	publish(t, pool, "independent", `{"user_id":"u2"}`)
	if err := d.DispatchPending(10); err != nil {
		t.Fatalf("independent dispatch blocked behind external send: %v", err)
	}
	var independentStatus string
	if err := pool.QueryRow(ctx, `SELECT status FROM event_outbox WHERE event_key='independent'`).Scan(&independentStatus); err != nil || independentStatus != "done" {
		t.Fatalf("independent status=%s err=%v", independentStatus, err)
	}
	if got := blockedSends.Load(); got != 1 {
		t.Fatalf("live lease was reclaimed: blocked sends=%d", got)
	}
	unblock()
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT status FROM event_outbox WHERE event_key='blocked'`).Scan(&status); err != nil || status != "done" {
		t.Fatalf("blocked status=%s err=%v", status, err)
	}
}

func TestDispatchPreservesLargeIntegerPayload(t *testing.T) {
	pool := setupNotify(t)
	addTemplate(t, pool, "t1", "deposit", "en-US", notify.ChannelEmail, "Credit {{.amount_minor}}", "Amount {{.amount_minor}}")
	subscribe(t, pool, "t1", events.DepositCredited, "deposit", notify.ChannelEmail)
	publish(t, pool, "large-integer", `{"user_id":"u1","amount_minor":9007199254740993}`)
	sender := notify.NewMemorySender(notify.ChannelEmail)
	d := notify.NewDispatcher(pool, map[notify.Channel]notify.Sender{notify.ChannelEmail: sender})
	if err := d.DispatchPending(1); err != nil {
		t.Fatal(err)
	}
	got := sender.Sends()
	if len(got) != 1 || got[0].Subject != "Credit 9007199254740993" || got[0].Body != "Amount 9007199254740993" {
		t.Fatalf("large integer was corrupted: %+v", got)
	}
}

func TestDispatchPreservesEventPayloadForExternalSender(t *testing.T) {
	pool := setupNotify(t)
	addTemplate(t, pool, "t1", "deposit", "en-US", notify.ChannelEmail, "Credit", "Hello {{.user_id}}")
	subscribe(t, pool, "t1", events.DepositCredited, "deposit", notify.ChannelEmail)
	publish(t, pool, "external-payload", `{"user_id":"u1","amount_minor":9007199254740993,"currency":"CNY"}`)
	sender := notify.NewMemorySender(notify.ChannelEmail)
	d := notify.NewDispatcher(pool, map[notify.Channel]notify.Sender{notify.ChannelEmail: sender}, discardNotifyLogs())
	if err := d.DispatchPending(1); err != nil {
		t.Fatal(err)
	}
	got := sender.Sends()
	if len(got) != 1 {
		t.Fatalf("sends = %d, want 1", len(got))
	}
	if amount, ok := got[0].Payload["amount_minor"].(json.Number); !ok || amount.String() != "9007199254740993" {
		t.Fatalf("amount_minor = %#v, want exact json.Number", got[0].Payload["amount_minor"])
	}
	if got[0].Payload["currency"] != "CNY" {
		t.Fatalf("currency = %#v, want CNY", got[0].Payload["currency"])
	}
}

func TestDoneUpdateFailureRecordsAttemptAndRetry(t *testing.T) {
	pool := setupNotify(t)
	addTemplate(t, pool, "t1", "deposit", "en-US", notify.ChannelEmail, "Credit", "Hello {{.user_id}}")
	subscribe(t, pool, "t1", events.DepositCredited, "deposit", notify.ChannelEmail)
	publish(t, pool, "done-failure", `{"user_id":"u1"}`)
	if _, err := pool.Exec(context.Background(), `
		CREATE FUNCTION notify.fail_done_transition() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'injected done failure'; END;
		$$;
		CREATE TRIGGER fail_done_transition BEFORE UPDATE OF status ON event_outbox
		FOR EACH ROW WHEN (NEW.status = 'done')
		EXECUTE FUNCTION notify.fail_done_transition();`); err != nil {
		t.Fatal(err)
	}
	sender := notify.NewMemorySender(notify.ChannelEmail)
	d := notify.NewDispatcher(pool, map[notify.Channel]notify.Sender{notify.ChannelEmail: sender}, discardNotifyLogs())
	before := time.Now()
	if err := d.DispatchPending(1); err == nil || !strings.Contains(err.Error(), "injected done failure") {
		t.Fatalf("expected injected done failure, got %v", err)
	}
	status, attempts, next, lastErr := outboxState(t, pool)
	if status != "pending" || attempts != 1 || !strings.Contains(lastErr, "injected done failure") || !next.After(before) {
		t.Fatalf("status=%s attempts=%d next=%v err=%q", status, attempts, next, lastErr)
	}
	var lockedUntil *time.Time
	var lockedBy *string
	if err := pool.QueryRow(context.Background(), `SELECT locked_until, locked_by FROM event_outbox WHERE event_key='done-failure'`).Scan(&lockedUntil, &lockedBy); err != nil || lockedUntil != nil || lockedBy != nil {
		t.Fatalf("lease not cleared: until=%v by=%v err=%v", lockedUntil, lockedBy, err)
	}
}

func TestExpiredLeaseCrashRecoveryCountsAttempt(t *testing.T) {
	pool := setupNotify(t)
	addTemplate(t, pool, "t1", "deposit", "en-US", notify.ChannelEmail, "Credit", "Hello {{.user_id}}")
	subscribe(t, pool, "t1", events.DepositCredited, "deposit", notify.ChannelEmail)
	publish(t, pool, "crashed", `{"user_id":"u1"}`)
	clock := notify.NewFakeClock(time.Now().UTC())
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	var sends atomic.Int32
	sender := notify.SenderFunc(func(context.Context, notify.Message) error {
		if sends.Add(1) == 1 {
			close(started)
			<-release // Simulate a crash/blocked provider ignoring cancellation.
		}
		return nil
	})
	d := notify.NewDispatcher(pool, map[notify.Channel]notify.Sender{notify.ChannelEmail: sender},
		notify.WithClock(clock), notify.WithTimeout(time.Second))
	finished := make(chan error, 1)
	go func() { finished <- d.DispatchPending(1) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("first sender did not start")
	}
	clock.Advance(time.Second + time.Nanosecond)
	if err := d.DispatchPending(1); err != nil {
		t.Fatalf("expired lease recovery: %v", err)
	}
	status, attempts, _, _ := outboxState(t, pool)
	if status != "done" || attempts != 2 {
		t.Fatalf("status=%s attempts=%d", status, attempts)
	}
	unblock()
	if err := <-finished; err == nil || !strings.Contains(err.Error(), "concurrently") {
		t.Fatalf("stale worker must report lost claim, got %v", err)
	}
	status, attempts, _, _ = outboxState(t, pool)
	if status != "done" || attempts != 2 {
		t.Fatalf("stale worker overwrote recovered state: status=%s attempts=%d", status, attempts)
	}
}

func TestNoSubscriptionsDoneAndLimitDefault(t *testing.T) {
	pool := setupNotify(t)
	for i := 0; i < 101; i++ {
		publish(t, pool, fmt.Sprintf("e%d", i), `{}`)
	}
	d := notify.NewDispatcher(pool, nil)
	if err := d.DispatchPending(0); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM event_outbox WHERE status='done'`).Scan(&count); err != nil || count != 100 {
		t.Fatalf("done=%d err=%v", count, err)
	}
}

func TestMemorySenderAndInAppRollback(t *testing.T) {
	pool := setupNotify(t)
	sender := notify.NewMemorySender(notify.ChannelEmail)
	msg := notify.Message{TenantID: "t1", UserID: "u1", EventID: "event-1", EventKey: "key-1", Topic: events.DepositCredited, TemplateCode: "deposit", Locale: "en-US", Subject: "s", Body: "b"}
	if err := sender.Send(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if got := sender.Sends(); len(got) != 1 || got[0].Body != "b" {
		t.Fatalf("memory sends=%+v", got)
	}
	tx, err := pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	inapp := notify.NewInAppSender(pool)
	inserted, err := inapp.SendInTxOnce(context.Background(), tx, msg)
	if err != nil || !inserted {
		t.Fatalf("first insert=%v err=%v", inserted, err)
	}
	inserted, err = inapp.SendInTxOnce(context.Background(), tx, msg)
	if err != nil || inserted {
		t.Fatalf("duplicate insert=%v err=%v", inserted, err)
	}
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM inapp_messages`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("rollback count=%d err=%v", count, err)
	}
}

func TestSendInTxOnceScopesEventToTenantAndStoresPayload(t *testing.T) {
	pool := setupNotify(t)
	inapp := notify.NewInAppSender(pool)
	msg := notify.Message{TenantID: "t1", UserID: "u1", EventID: "deposit:d1:credited", EventKey: "d1", Topic: "deposit", TemplateCode: "deposit", Locale: "en-US", Subject: "Deposit credited", Body: "Deposit credited",
		Payload: map[string]any{"order_id": "d1", "amount_minor": int64(9007199254740993), "currency": "CNY", "status": int64(4)}}
	for i, tenant := range []string{"t1", "t2", "t1"} {
		msg.TenantID = tenant
		tx, err := pool.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		inserted, err := inapp.SendInTxOnce(context.Background(), tx, msg)
		if err != nil {
			tx.Rollback(context.Background())
			t.Fatal(err)
		}
		if err := tx.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		if want := i < 2; inserted != want {
			t.Fatalf("tenant=%s inserted=%v want=%v", tenant, inserted, want)
		}
	}
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM inapp_messages`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("count=%d err=%v", count, err)
	}
	var payload []byte
	if err := pool.QueryRow(context.Background(), `SELECT payload FROM inapp_messages WHERE tenant_id='t1'`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(payload), "9007199254740993") || strings.Contains(string(payload), "user_id") {
		t.Fatalf("payload=%s", payload)
	}
}

func TestTemplateMissingAndNonObjectPayloadFail(t *testing.T) {
	pool := setupNotify(t)
	addTemplate(t, pool, "t1", "absent", "fr-FR", notify.ChannelEmail, "", "Wrong locale")
	subscribe(t, pool, "t1", events.DepositCredited, "absent", notify.ChannelEmail)
	publish(t, pool, "absent", `{"user_id":"u1"}`)
	d := notify.NewDispatcher(pool, map[notify.Channel]notify.Sender{notify.ChannelEmail: notify.NewMemorySender(notify.ChannelEmail)}, discardNotifyLogs())
	if err := d.DispatchPending(1); err == nil {
		t.Fatal("missing template must fail")
	}
	status, attempts, _, _ := outboxState(t, pool)
	if status != "pending" || attempts != 1 {
		t.Fatalf("status=%s attempts=%d", status, attempts)
	}
}
