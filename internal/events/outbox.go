package events

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"
)

// OutboxPublisher appends events without dispatching them in the caller's transaction.
type OutboxPublisher struct {
	pool *pgxpool.Pool
}

// NewOutboxPublisher creates a publisher backed by the notify event_outbox table.
func NewOutboxPublisher(pool *pgxpool.Pool) *OutboxPublisher {
	return &OutboxPublisher{pool: pool}
}

// Publish atomically records an event. Duplicate (tenant, topic, key) is a no-op.
func (p *OutboxPublisher) Publish(ctx context.Context, evt Event) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("events: begin publish: %w", err)
	}
	defer tx.Rollback(context.Background())
	if err := p.PublishInTx(ctx, tx, evt); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("events: commit publish: %w", err)
	}
	return nil
}

// PublishInTx records an event inside an existing domain transaction so the
// business change and outbox append commit or roll back together.
func (p *OutboxPublisher) PublishInTx(ctx context.Context, tx pgx.Tx, evt Event) error {
	if strings.TrimSpace(evt.TenantID) == "" || strings.TrimSpace(evt.Topic) == "" || strings.TrimSpace(evt.Key) == "" {
		return fmt.Errorf("events: tenant, topic and key are required")
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(evt.Payload, &object); err != nil || object == nil {
		return fmt.Errorf("events: payload must be a valid JSON object")
	}
	occurred := evt.OccurredAt
	if occurred.IsZero() {
		occurred = time.Now().UTC()
	}
	_, err := tx.Exec(ctx, `INSERT INTO event_outbox
		(id, tenant_id, topic, event_key, payload, occurred_at)
		VALUES ($1,$2,$3,$4,$5,$6)
		ON CONFLICT (tenant_id, topic, event_key) DO NOTHING`,
		ulid.Make().String(), evt.TenantID, evt.Topic, evt.Key, evt.Payload, occurred)
	if err != nil {
		return fmt.Errorf("events: insert outbox: %w", err)
	}
	return nil
}
