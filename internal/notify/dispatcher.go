package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const defaultDispatchTimeout = 5 * time.Second

// Clock supplies retry scheduling time and is replaceable in tests.
type Clock interface {
	Now() time.Time
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now().UTC() }

// FakeClock is a concurrency-safe manually advanced Clock.
type FakeClock struct {
	mu  sync.Mutex
	now time.Time
}

// NewFakeClock creates a clock starting at now.
func NewFakeClock(now time.Time) *FakeClock {
	return &FakeClock{now: now}
}

// Now returns the current fake time.
func (c *FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance moves the fake clock forward.
func (c *FakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// Option configures a Dispatcher.
type Option func(*Dispatcher)

// Dispatcher delivers due outbox rows. Row locks serialize concurrent workers;
// in-app writes and the done transition commit atomically. Email/SMS are only
// at-least-once: a crash after provider acceptance but before commit may resend.
type Dispatcher struct {
	pool      *pgxpool.Pool
	senders   map[Channel]Sender
	clock     Clock
	maxAtt    int
	baseDelay time.Duration
	maxDelay  time.Duration
	timeout   time.Duration
	logger    *slog.Logger
}

// WithClock replaces the retry clock.
func WithClock(clock Clock) Option { return func(d *Dispatcher) { d.clock = clock } }

// WithMaxAttempts sets the total attempt cap, including the initial attempt.
func WithMaxAttempts(n int) Option {
	return func(d *Dispatcher) {
		if n > 0 {
			d.maxAtt = n
		}
	}
}

// WithBaseDelay sets the first retry delay; later delays double up to the cap.
func WithBaseDelay(delay time.Duration) Option {
	return func(d *Dispatcher) {
		if delay >= 0 {
			d.baseDelay = delay
		}
	}
}

// WithMaxDelay caps exponential retry delays.
func WithMaxDelay(delay time.Duration) Option {
	return func(d *Dispatcher) {
		if delay >= 0 {
			d.maxDelay = delay
		}
	}
}

// WithTimeout sets the timeout for each event's delivery transaction.
func WithTimeout(timeout time.Duration) Option {
	return func(d *Dispatcher) {
		if timeout > 0 {
			d.timeout = timeout
		}
	}
}

// WithLogger sets the metadata-only logger.
func WithLogger(logger *slog.Logger) Option {
	return func(d *Dispatcher) {
		if logger != nil {
			d.logger = logger
		}
	}
}

// NewDispatcher creates a dispatcher. A non-positive batch limit defaults to 100.
func NewDispatcher(pool *pgxpool.Pool, senders map[Channel]Sender, opts ...Option) *Dispatcher {
	d := &Dispatcher{
		pool: pool, senders: senders, clock: systemClock{}, maxAtt: 4,
		baseDelay: time.Second, maxDelay: time.Minute, timeout: defaultDispatchTimeout,
		logger: slog.Default(),
	}
	for _, opt := range opts {
		opt(d)
	}
	return d
}

type outboxEvent struct {
	id, tenant, topic, key string
	payload                []byte
	attempts               int
}

// DispatchPending processes up to limit due events, committing each event
// independently. Delivery failures are committed with retry/dead state and
// returned together so callers can observe them without losing bookkeeping.
func (d *Dispatcher) DispatchPending(limit int) error {
	if limit <= 0 {
		limit = 100
	}
	scanCtx, scanCancel := context.WithTimeout(context.Background(), d.timeout)
	defer scanCancel()
	rows, err := d.pool.Query(scanCtx, `SELECT id FROM event_outbox
		WHERE status = 'pending' AND (next_retry_at IS NULL OR next_retry_at <= $1)
		ORDER BY created_at, id LIMIT $2`, d.clock.Now(), limit)
	if err != nil {
		return fmt.Errorf("notify: scan outbox: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("notify: scan outbox id: %w", err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("notify: iterate outbox: %w", err)
	}
	var deliveryErrs []error
	for _, id := range ids {
		if err := d.dispatchOne(context.Background(), id); err != nil {
			deliveryErrs = append(deliveryErrs, err)
		}
	}
	return errors.Join(deliveryErrs...)
}

func (d *Dispatcher) dispatchOne(parent context.Context, id string) error {
	ctx, cancel := context.WithTimeout(parent, d.timeout)
	defer cancel()
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("notify: begin dispatch: %w", err)
	}
	defer tx.Rollback(context.Background())
	var evt outboxEvent
	err = tx.QueryRow(ctx, `SELECT id, tenant_id, topic, event_key, payload, attempts
		FROM event_outbox WHERE id = $1 AND status = 'pending'
		AND (next_retry_at IS NULL OR next_retry_at <= $2)
		FOR UPDATE SKIP LOCKED`, id, d.clock.Now()).Scan(&evt.id, &evt.tenant, &evt.topic, &evt.key, &evt.payload, &evt.attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("notify: commit skipped dispatch: %w", err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("notify: lock outbox: %w", err)
	}
	if err := d.deliver(ctx, tx, evt); err != nil {
		if ctx.Err() != nil {
			// A timed-out transaction is aborted, so bookkeeping needs its own
			// short transaction. The attempts predicate makes this safe if the
			// original transaction's outcome was ambiguous.
			_ = tx.Rollback(context.Background())
			if recordErr := d.recordFailure(evt, err); recordErr != nil {
				return recordErr
			}
			return fmt.Errorf("notify: deliver event %s: %w", evt.id, err)
		}
		attempts := evt.attempts + 1
		status := "pending"
		var next interface{}
		if attempts >= d.maxAtt {
			status = "dead"
		} else {
			next = d.clock.Now().Add(d.backoff(attempts))
		}
		lastErr := err.Error()
		if len(lastErr) > 1000 {
			lastErr = lastErr[:1000]
		}
		if _, updateErr := tx.Exec(ctx, `UPDATE event_outbox
			SET status=$2, attempts=$3, next_retry_at=$4, last_error=$5, updated_at=now()
			WHERE id=$1`, evt.id, status, attempts, next, lastErr); updateErr != nil {
			return fmt.Errorf("notify: record dispatch failure: %w", updateErr)
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("notify: commit dispatch failure: %w", err)
		}
		d.logger.WarnContext(ctx, "notification delivery failed", "event_id", evt.id, "status", status, "attempts", attempts)
		return fmt.Errorf("notify: deliver event %s: %w", evt.id, err)
	}
	if _, err := tx.Exec(ctx, `UPDATE event_outbox SET status='done', next_retry_at=NULL,
		last_error=NULL, completed_at=now(), updated_at=now() WHERE id=$1`, evt.id); err != nil {
		return fmt.Errorf("notify: mark outbox done: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("notify: commit dispatch: %w", err)
	}
	return nil
}

func (d *Dispatcher) recordFailure(evt outboxEvent, deliveryErr error) error {
	ctx, cancel := context.WithTimeout(context.Background(), d.timeout)
	defer cancel()
	attempts := evt.attempts + 1
	status := "pending"
	var next any
	if attempts >= d.maxAtt {
		status = "dead"
	} else {
		next = d.clock.Now().Add(d.backoff(attempts))
	}
	lastErr := deliveryErr.Error()
	if len(lastErr) > 1000 {
		lastErr = lastErr[:1000]
	}
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("notify: begin failure bookkeeping: %w", err)
	}
	defer tx.Rollback(context.Background())
	tag, err := tx.Exec(ctx, `UPDATE event_outbox
		SET status=$2, attempts=$3, next_retry_at=$4, last_error=$5, updated_at=now()
		WHERE id=$1 AND status='pending' AND attempts=$6`, evt.id, status, attempts, next, lastErr, evt.attempts)
	if err != nil {
		return fmt.Errorf("notify: record dispatch failure: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("notify: record dispatch failure: event %s changed concurrently", evt.id)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("notify: commit dispatch failure: %w", err)
	}
	return nil
}

func (d *Dispatcher) backoff(attempts int) time.Duration {
	delay := d.baseDelay
	for i := 1; i < attempts && delay < d.maxDelay; i++ {
		if delay > d.maxDelay/2 {
			return d.maxDelay
		}
		delay *= 2
	}
	if delay > d.maxDelay {
		return d.maxDelay
	}
	return delay
}

func (d *Dispatcher) deliver(ctx context.Context, tx pgx.Tx, evt outboxEvent) error {
	rows, err := tx.Query(ctx, `SELECT template_code, channel FROM notify_subscriptions
		WHERE tenant_id=$1 AND topic=$2 ORDER BY id`, evt.tenant, evt.topic)
	if err != nil {
		return fmt.Errorf("notify: load subscriptions: %w", err)
	}
	type subscription struct {
		code    string
		channel Channel
	}
	var subs []subscription
	for rows.Next() {
		var sub subscription
		if err := rows.Scan(&sub.code, &sub.channel); err != nil {
			rows.Close()
			return fmt.Errorf("notify: scan subscription: %w", err)
		}
		subs = append(subs, sub)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("notify: iterate subscriptions: %w", err)
	}
	if len(subs) == 0 {
		return nil
	}
	var payload map[string]any
	if err := json.Unmarshal(evt.payload, &payload); err != nil || payload == nil {
		return fmt.Errorf("notify: event payload must be a JSON object")
	}
	userID, _ := payload["user_id"].(string)
	locale, _ := payload["locale"].(string)
	if strings.TrimSpace(locale) == "" {
		locale = "en-US"
	}
	if strings.TrimSpace(userID) == "" {
		return fmt.Errorf("notify: subscribed event requires user_id")
	}
	for _, sub := range subs {
		sender := d.senders[sub.channel]
		if sender == nil {
			return fmt.Errorf("notify: no sender for channel %s", sub.channel)
		}
		subject, body, resolved, err := d.render(ctx, tx, evt.tenant, sub.code, sub.channel, locale, payload)
		if err != nil {
			return err
		}
		msg := Message{TenantID: evt.tenant, UserID: userID, EventID: evt.id, EventKey: evt.key,
			Topic: evt.topic, TemplateCode: sub.code, Locale: resolved, Subject: subject, Body: body}
		if sub.channel == ChannelInApp {
			txSender, ok := sender.(TransactionalSender)
			if !ok {
				return fmt.Errorf("notify: inapp sender must support SendInTx")
			}
			err = txSender.SendInTx(ctx, tx, msg)
		} else {
			err = sender.Send(ctx, msg)
		}
		if err != nil {
			return fmt.Errorf("notify: send %s via %s: %w", sub.code, sub.channel, err)
		}
	}
	return nil
}

func (d *Dispatcher) render(ctx context.Context, tx pgx.Tx, tenant, code string, channel Channel, requested string, payload map[string]any) (subject, body, resolved string, err error) {
	requested = strings.TrimSpace(requested)
	language := strings.SplitN(requested, "-", 2)[0]
	err = tx.QueryRow(ctx, `SELECT subject, body, locale FROM notify_templates
		WHERE tenant_id=$1 AND code=$2 AND channel=$3
		AND lower(locale) IN (lower($4), lower($5), 'en-us')
		ORDER BY CASE WHEN lower(locale)=lower($4) THEN 0 WHEN lower(locale)=lower($5) THEN 1 ELSE 2 END, locale
		LIMIT 1`, tenant, code, channel, requested, language).Scan(&subject, &body, &resolved)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", "", fmt.Errorf("notify: missing template %s for %s/%s", code, channel, requested)
	}
	if err != nil {
		return "", "", "", fmt.Errorf("notify: load template: %w", err)
	}
	subject, err = executeTemplate(subject, payload)
	if err != nil {
		return "", "", "", fmt.Errorf("notify: render subject %s: %w", code, err)
	}
	body, err = executeTemplate(body, payload)
	if err != nil {
		return "", "", "", fmt.Errorf("notify: render body %s: %w", code, err)
	}
	return subject, body, resolved, nil
}

func executeTemplate(text string, payload map[string]any) (string, error) {
	tmpl, err := template.New("notification").Option("missingkey=error").Parse(text)
	if err != nil {
		return "", fmt.Errorf("parse template: %w", err)
	}
	var out bytes.Buffer
	if err := tmpl.Execute(&out, payload); err != nil {
		return "", fmt.Errorf("execute template: %w", err)
	}
	return out.String(), nil
}
