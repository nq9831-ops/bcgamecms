// Package notify renders subscribed domain events and delivers notifications.
package notify

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"
)

// Channel identifies a notification delivery channel.
type Channel string

// Supported notification channels.
const (
	ChannelInApp Channel = "inapp"
	ChannelEmail Channel = "email"
	ChannelSMS   Channel = "sms"
)

// Message is rendered content ready for a channel sender.
type Message struct {
	TenantID     string
	UserID       string
	EventID      string
	EventKey     string
	Topic        string
	TemplateCode string
	Locale       string
	Subject      string
	Body         string
	Payload      map[string]any
}

// Sender delivers one rendered message.
type Sender interface {
	Send(ctx context.Context, msg Message) error
}

// SenderFunc adapts a function to Sender.
type SenderFunc func(context.Context, Message) error

// Send calls f.
func (f SenderFunc) Send(ctx context.Context, msg Message) error { return f(ctx, msg) }

// TransactionalSender delivers in-app messages using the dispatcher's transaction.
type TransactionalSender interface {
	SendInTx(ctx context.Context, tx pgx.Tx, msg Message) error
}

// InAppSender persists messages in the current database schema.
type InAppSender struct {
	pool *pgxpool.Pool
}

// NewInAppSender creates a database-backed in-app sender.
func NewInAppSender(pool *pgxpool.Pool) *InAppSender { return &InAppSender{pool: pool} }

// Send persists a message in its own transaction.
func (s *InAppSender) Send(ctx context.Context, msg Message) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("notify: begin inapp: %w", err)
	}
	defer tx.Rollback(context.Background())
	if err := s.SendInTx(ctx, tx, msg); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("notify: commit inapp: %w", err)
	}
	return nil
}

// SendInTx idempotently inserts an inbox message while retaining the caller's
// outbox row lock. An ambiguous external-provider crash cannot apply here.
func (s *InAppSender) SendInTx(ctx context.Context, tx pgx.Tx, msg Message) error {
	_, err := s.SendInTxOnce(ctx, tx, msg)
	return err
}

// SendInTxOnce inserts an inbox message at most once per tenant and event.
// It returns false when the tenant event already exists.
func (s *InAppSender) SendInTxOnce(ctx context.Context, tx pgx.Tx, msg Message) (bool, error) {
	payload := msg.Payload
	if payload == nil {
		payload = map[string]any{}
	}
	var id string
	err := tx.QueryRow(ctx, `INSERT INTO inapp_messages
		(id, tenant_id, user_id, event_id, event_key, topic, template_code, subject, body, locale, payload)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		ON CONFLICT DO NOTHING RETURNING id`,
		ulid.Make().String(), msg.TenantID, msg.UserID, msg.EventID, msg.EventKey,
		msg.Topic, msg.TemplateCode, msg.Subject, msg.Body, msg.Locale, payload).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("notify: insert inapp: %w", err)
	}
	return true, nil
}

// MemorySender records sends in memory and never contacts an external provider.
// Its recorded sends are test doubles for email/SMS, not durable delivery proof.
type MemorySender struct {
	channel Channel
	mu      sync.Mutex
	sends   []Message
}

// NewMemorySender creates a concurrency-safe recording sender.
func NewMemorySender(channel Channel) *MemorySender { return &MemorySender{channel: channel} }

// Send records a copy of the message.
func (s *MemorySender) Send(_ context.Context, msg Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sends = append(s.sends, msg)
	return nil
}

// Sends returns a snapshot of recorded messages.
func (s *MemorySender) Sends() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Message(nil), s.sends...)
}
