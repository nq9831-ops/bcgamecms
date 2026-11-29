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
	"github.com/oklog/ulid/v2"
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

// Dispatcher delivers due outbox rows using short, expiring dispatch leases.
// In-app writes and the done transition commit atomically, without holding a
// transaction during external sends. Email/SMS are only at-least-once: a crash
// after provider acceptance but before commit may resend.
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

// WithTimeout sets the timeout for each dispatch phase.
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
	lockedBy               string
}

const dueOutboxPredicate = `((status = 'pending' AND (next_retry_at IS NULL OR next_retry_at <= $1))
	OR (status = 'processing' AND locked_until <= $1))`

// DispatchPending processes up to limit due events, committing each event
// independently. Delivery failures are committed with retry/dead state and
// returned together so callers can observe them without losing bookkeeping.
func (d *Dispatcher) DispatchPending(limit int) error {
	return d.DispatchPendingContext(context.Background(), limit)
}

// DispatchPendingContext is DispatchPending with caller-controlled cancellation.
// Cancellation stops new events from starting; the active event observes it
// through its existing phase timeouts while finalization remains bounded by a
// short background context.
func (d *Dispatcher) DispatchPendingContext(ctx context.Context, limit int) error {
	if limit <= 0 {
		limit = 100
	}
	scanCtx, scanCancel := context.WithTimeout(ctx, d.timeout)
	defer scanCancel()
	rows, err := d.pool.Query(scanCtx, `SELECT id FROM event_outbox
		WHERE `+dueOutboxPredicate+`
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
		if err := ctx.Err(); err != nil {
			deliveryErrs = append(deliveryErrs, err)
			break
		}
		if err := d.dispatchOne(ctx, id); err != nil {
			deliveryErrs = append(deliveryErrs, err)
		}
	}
	return errors.Join(deliveryErrs...)
}

func (d *Dispatcher) dispatchOne(parent context.Context, id string) error {
	evt, claimed, err := d.claim(parent, id)
	if err != nil || !claimed {
		return err
	}
	deliveryCtx, deliveryCancel := context.WithTimeout(parent, d.timeout)
	defer deliveryCancel()
	deliveries, err := d.prepareDeliveries(deliveryCtx, evt)
	if err == nil {
		for _, delivery := range deliveries {
			if delivery.channel != ChannelInApp {
				if sendErr := delivery.sender.Send(deliveryCtx, delivery.message); sendErr != nil {
					err = fmt.Errorf("notify: send %s via %s: %w", delivery.message.TemplateCode, delivery.channel, sendErr)
					break
				}
			}
		}
	}
	if err != nil {
		return d.failDispatch(evt, err)
	}
	if err := d.finalize(evt, deliveries); err != nil {
		return d.failDispatch(evt, err)
	}
	return nil
}

func (d *Dispatcher) claim(parent context.Context, id string) (outboxEvent, bool, error) {
	ctx, cancel := context.WithTimeout(parent, d.timeout)
	defer cancel()
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return outboxEvent{}, false, fmt.Errorf("notify: begin dispatch claim: %w", err)
	}
	defer tx.Rollback(context.Background())
	var evt outboxEvent
	err = tx.QueryRow(ctx, `SELECT id, tenant_id, topic, event_key, payload, attempts
		FROM event_outbox WHERE id = $2 AND `+dueOutboxPredicate+`
		FOR UPDATE SKIP LOCKED`, d.clock.Now(), id).Scan(&evt.id, &evt.tenant, &evt.topic, &evt.key, &evt.payload, &evt.attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return outboxEvent{}, false, nil
	}
	if err != nil {
		return outboxEvent{}, false, fmt.Errorf("notify: lock outbox: %w", err)
	}
	if evt.attempts >= d.maxAtt {
		exhaustionErr := fmt.Errorf("notify: event %s attempts exhausted (%d >= %d)", evt.id, evt.attempts, d.maxAtt)
		if _, err := tx.Exec(ctx, `UPDATE event_outbox SET status='dead', next_retry_at=NULL,
			last_error=$2, completed_at=now(), locked_until=NULL, locked_by=NULL, updated_at=now() WHERE id=$1`,
			evt.id, exhaustionErr.Error()); err != nil {
			return outboxEvent{}, false, fmt.Errorf("notify: mark exhausted outbox dead: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return outboxEvent{}, false, fmt.Errorf("notify: commit exhausted outbox: %w", err)
		}
		return outboxEvent{}, false, exhaustionErr
	}
	evt.lockedBy = ulid.Make().String()
	if _, err := tx.Exec(ctx, `UPDATE event_outbox SET status='processing',
		attempts=attempts+1, locked_by=$2, locked_until=$3, updated_at=now() WHERE id=$1`,
		evt.id, evt.lockedBy, d.clock.Now().Add(d.timeout)); err != nil {
		return outboxEvent{}, false, fmt.Errorf("notify: lease outbox: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return outboxEvent{}, false, fmt.Errorf("notify: commit dispatch claim: %w", err)
	}
	evt.attempts++
	return evt, true, nil
}

type delivery struct {
	sender  Sender
	channel Channel
	message Message
}

func (d *Dispatcher) prepareDeliveries(parent context.Context, evt outboxEvent) ([]delivery, error) {
	ctx, cancel := context.WithTimeout(parent, d.timeout)
	defer cancel()
	rows, err := d.pool.Query(ctx, `SELECT template_code, channel FROM notify_subscriptions
		WHERE tenant_id=$1 AND topic=$2 ORDER BY id`, evt.tenant, evt.topic)
	if err != nil {
		return nil, fmt.Errorf("notify: load subscriptions: %w", err)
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
			return nil, fmt.Errorf("notify: scan subscription: %w", err)
		}
		subs = append(subs, sub)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("notify: iterate subscriptions: %w", err)
	}
	if len(subs) == 0 {
		return nil, nil
	}
	var payload map[string]any
	decoder := json.NewDecoder(bytes.NewReader(evt.payload))
	decoder.UseNumber()
	if err := decoder.Decode(&payload); err != nil || payload == nil {
		return nil, fmt.Errorf("notify: event payload must be a JSON object")
	}
	userID, _ := payload["user_id"].(string)
	locale, _ := payload["locale"].(string)
	if strings.TrimSpace(locale) == "" {
		locale = "en-US"
	}
	if strings.TrimSpace(userID) == "" {
		return nil, fmt.Errorf("notify: subscribed event requires user_id")
	}
	deliveries := make([]delivery, 0, len(subs))
	// Validate every sender and template before causing any external side effect.
	for _, sub := range subs {
		sender := d.senders[sub.channel]
		if sender == nil {
			return nil, fmt.Errorf("notify: no sender for channel %s", sub.channel)
		}
		if sub.channel == ChannelInApp {
			if _, ok := sender.(TransactionalSender); !ok {
				return nil, fmt.Errorf("notify: inapp sender must support SendInTx")
			}
		}
		subject, body, resolved, err := d.render(ctx, evt.tenant, sub.code, sub.channel, locale, payload)
		if err != nil {
			return nil, err
		}
		deliveries = append(deliveries, delivery{sender: sender, channel: sub.channel,
			message: Message{TenantID: evt.tenant, UserID: userID, EventID: dispatcherEventID(evt.id, sub.code), EventKey: evt.key,
				Topic: evt.topic, TemplateCode: sub.code, Locale: resolved, Subject: subject, Body: body, Payload: payload}})
	}
	return deliveries, nil
}

// dispatcherEventID namespaces an outbox delivery by its template. Length
// prefixes keep the value unambiguous when either component contains ':'.
func dispatcherEventID(outboxID, templateCode string) string {
	return fmt.Sprintf("outbox:%d:%s:%d:%s", len(outboxID), outboxID, len(templateCode), templateCode)
}

func (d *Dispatcher) finalize(evt outboxEvent, deliveries []delivery) error {
	ctx, cancel := context.WithTimeout(context.Background(), d.timeout)
	defer cancel()
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("notify: begin finalization: %w", err)
	}
	defer tx.Rollback(context.Background())
	var id string
	if err := tx.QueryRow(ctx, `SELECT id FROM event_outbox WHERE id=$1
		AND status='processing' AND locked_by=$2 FOR UPDATE`, evt.id, evt.lockedBy).Scan(&id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("notify: finalize event %s: dispatch claim changed concurrently", evt.id)
		}
		return fmt.Errorf("notify: lock dispatch claim: %w", err)
	}
	for _, item := range deliveries {
		if item.channel == ChannelInApp {
			if err := item.sender.(TransactionalSender).SendInTx(ctx, tx, item.message); err != nil {
				return fmt.Errorf("notify: send %s via %s: %w", item.message.TemplateCode, item.channel, err)
			}
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE event_outbox SET status='done', next_retry_at=NULL,
		last_error=NULL, completed_at=now(), locked_until=NULL, locked_by=NULL, updated_at=now() WHERE id=$1`, evt.id); err != nil {
		return fmt.Errorf("notify: mark outbox done: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("notify: commit dispatch: %w", err)
	}
	return nil
}

func (d *Dispatcher) failDispatch(evt outboxEvent, deliveryErr error) error {
	if err := d.recordFailure(evt, deliveryErr); err != nil {
		return errors.Join(fmt.Errorf("notify: deliver event %s: %w", evt.id, deliveryErr), err)
	}
	return fmt.Errorf("notify: deliver event %s: %w", evt.id, deliveryErr)
}

func (d *Dispatcher) recordFailure(evt outboxEvent, deliveryErr error) error {
	ctx, cancel := context.WithTimeout(context.Background(), d.timeout)
	defer cancel()
	status := "pending"
	var next any
	if IsPermanent(deliveryErr) || evt.attempts >= d.maxAtt {
		status = "dead"
	} else {
		delay := d.backoff(evt.attempts)
		var providerErr *DeliveryError
		if errors.As(deliveryErr, &providerErr) && providerErr.RetryAfter > delay {
			delay = providerErr.RetryAfter
		}
		next = d.clock.Now().Add(delay)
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
		SET status=$2, next_retry_at=$3, last_error=$4,
		completed_at=CASE WHEN $2='dead' THEN now() ELSE NULL END,
		locked_until=NULL, locked_by=NULL, updated_at=now()
		WHERE id=$1 AND status='processing' AND locked_by=$5`,
		evt.id, status, next, lastErr, evt.lockedBy)
	if err != nil {
		return fmt.Errorf("notify: record dispatch failure: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("notify: record dispatch failure: event %s dispatch claim changed concurrently", evt.id)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("notify: commit dispatch failure: %w", err)
	}
	d.logger.WarnContext(ctx, "notification delivery failed", "event_id", evt.id, "status", status, "attempts", evt.attempts)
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

func (d *Dispatcher) render(ctx context.Context, tenant, code string, channel Channel, requested string, payload map[string]any) (subject, body, resolved string, err error) {
	requested = strings.TrimSpace(requested)
	language := strings.SplitN(requested, "-", 2)[0]
	err = d.pool.QueryRow(ctx, `SELECT subject, body, locale FROM notify_templates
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
