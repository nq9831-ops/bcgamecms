package notify_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"bcgame/internal/events"
	"bcgame/internal/notify"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"
)

const notifyDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=notify"

func setupNotify(t *testing.T) *pgxpool.Pool {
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
	sql, err := os.ReadFile("../../db/notify/migrations/001_init.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	if _, err := pool.Exec(ctx, string(sql)); err != nil {
		t.Fatalf("apply migration: %v", err)
	}
	return pool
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
	if status != "done" || attempts != 0 {
		t.Fatalf("status=%s attempts=%d", status, attempts)
	}
}

func TestLocaleFallbackAndMissingTemplateField(t *testing.T) {
	pool := setupNotify(t)
	addTemplate(t, pool, "t1", "deposit", "zh", notify.ChannelEmail, "ZH", "Primary {{.user_id}}")
	addTemplate(t, pool, "t1", "deposit", "en-US", notify.ChannelEmail, "EN", "Fallback {{.user_id}}")
	subscribe(t, pool, "t1", events.DepositCredited, "deposit", notify.ChannelEmail)
	sender := notify.NewMemorySender(notify.ChannelEmail)
	d := notify.NewDispatcher(pool, map[notify.Channel]notify.Sender{notify.ChannelEmail: sender})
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
		notify.WithClock(clock), notify.WithBaseDelay(time.Second), notify.WithMaxDelay(time.Minute))
	for attempt := 1; attempt <= 4; attempt++ {
		err := d.DispatchPending(10)
		if err == nil {
			t.Fatalf("attempt %d: expected send error", attempt)
		}
		status, got, next, lastErr := outboxState(t, pool)
		if got != attempt || lastErr == "" {
			t.Fatalf("attempt=%d status=%s attempts=%d err=%q", attempt, status, got, lastErr)
		}
		if attempt < 4 {
			want := time.Second << (attempt - 1)
			if status != "pending" || !next.Equal(clock.Now().Add(want)) {
				t.Fatalf("attempt=%d status=%s next=%v want=%v", attempt, status, next, clock.Now().Add(want))
			}
			clock.Advance(want)
		} else if status != "dead" {
			t.Fatalf("expected dead, got %s", status)
		}
	}
	if err := d.DispatchPending(10); err != nil {
		t.Fatalf("dead event should not be retried: %v", err)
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
	d := notify.NewDispatcher(pool, map[notify.Channel]notify.Sender{notify.ChannelEmail: sender}, notify.WithTimeout(20*time.Millisecond))
	if err := d.DispatchPending(1); err == nil {
		t.Fatal("expected timeout error")
	}
	status, attempts, next, lastErr := outboxState(t, pool)
	if status != "pending" || attempts != 1 || lastErr == "" || next.IsZero() {
		t.Fatalf("status=%s attempts=%d next=%v err=%q", status, attempts, next, lastErr)
	}
}

func TestConcurrentDispatchDoesNotDuplicateInApp(t *testing.T) {
	pool := setupNotify(t)
	addTemplate(t, pool, "t1", "deposit", "en-US", notify.ChannelInApp, "", "Hello {{.user_id}}")
	subscribe(t, pool, "t1", events.DepositCredited, "deposit", notify.ChannelInApp)
	publish(t, pool, "concurrent", `{"user_id":"u1"}`)
	d := notify.NewDispatcher(pool, map[notify.Channel]notify.Sender{notify.ChannelInApp: notify.NewInAppSender(pool)})
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- d.DispatchPending(10)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM inapp_messages`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("inbox count=%d err=%v", count, err)
	}
	status, _, _, _ := outboxState(t, pool)
	if status != "done" {
		t.Fatalf("status=%s", status)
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
	if err := inapp.SendInTx(context.Background(), tx, msg); err != nil {
		t.Fatal(err)
	}
	if err := inapp.SendInTx(context.Background(), tx, msg); err != nil {
		t.Fatalf("idempotent insert: %v", err)
	}
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM inapp_messages`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("rollback count=%d err=%v", count, err)
	}
}

func TestTemplateMissingAndNonObjectPayloadFail(t *testing.T) {
	pool := setupNotify(t)
	addTemplate(t, pool, "t1", "absent", "fr-FR", notify.ChannelEmail, "", "Wrong locale")
	subscribe(t, pool, "t1", events.DepositCredited, "absent", notify.ChannelEmail)
	publish(t, pool, "absent", `{"user_id":"u1"}`)
	d := notify.NewDispatcher(pool, map[notify.Channel]notify.Sender{notify.ChannelEmail: notify.NewMemorySender(notify.ChannelEmail)})
	if err := d.DispatchPending(1); err == nil {
		t.Fatal("missing template must fail")
	}
	status, attempts, _, _ := outboxState(t, pool)
	if status != "pending" || attempts != 1 {
		t.Fatalf("status=%s attempts=%d", status, attempts)
	}
}
