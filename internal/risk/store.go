package risk

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Clock supplies the UTC time used for risk events and decisions.
type Clock interface {
	Now() time.Time
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

// Store persists risk events and decisions.
type Store struct {
	pool  *pgxpool.Pool
	clock Clock
}

// Option configures a Store.
type Option func(*Store)

// WithClock replaces the system clock.
func WithClock(clock Clock) Option {
	return func(store *Store) { store.clock = clock }
}

// NewStore creates a risk store backed by pool.
func NewStore(pool *pgxpool.Pool, options ...Option) *Store {
	store := &Store{pool: pool, clock: systemClock{}}
	for _, option := range options {
		option(store)
	}
	return store
}

// RecordEvent appends a successful business event for later evaluations.
func (s *Store) RecordEvent(ctx context.Context, req Request) error {
	if err := validateRequest(req); err != nil {
		return err
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO risk_events (tenant_id, user_id, ip, device_id, scene, amount_minor, currency, occurred_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		req.TenantID, req.UserID, req.IP, req.DeviceID, req.Scene, req.AmountMinor, req.Currency, s.clock.Now().UTC(),
	); err != nil {
		return fmt.Errorf("risk: record event: %w", err)
	}
	return nil
}
