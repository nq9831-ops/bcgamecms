package risk

import (
	"context"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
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
	pool   *pgxpool.Pool
	clock  Clock
	schema string
}

var riskSchemaPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Option configures a Store.
type Option func(*Store)

// WithClock replaces the system clock.
func WithClock(clock Clock) Option {
	return func(store *Store) { store.clock = clock }
}

// NewStore creates a risk store backed by pool.
func NewStore(pool *pgxpool.Pool, options ...Option) *Store {
	return newStore(pool, "", options...)
}

// NewStoreWithSchema creates a risk store using a validated, isolated schema.
// NewStore remains compatible with connections whose search_path selects risk.
func NewStoreWithSchema(pool *pgxpool.Pool, schema string) (*Store, error) {
	if pool == nil {
		return nil, fmt.Errorf("risk: nil pool")
	}
	if !validRiskSchema(schema) {
		return nil, fmt.Errorf("risk: invalid schema %q", schema)
	}
	return newStore(pool, schema), nil
}

func newStore(pool *pgxpool.Pool, schema string, options ...Option) *Store {
	store := &Store{pool: pool, clock: systemClock{}, schema: schema}
	for _, option := range options {
		option(store)
	}
	return store
}

func validRiskSchema(schema string) bool {
	return len(schema) <= 63 && riskSchemaPattern.MatchString(schema)
}

func (s *Store) table(name string) string {
	if s.schema == "" {
		return name
	}
	return pgx.Identifier{s.schema, name}.Sanitize()
}

// RecordEvent appends a successful business event for later evaluations.
func (s *Store) RecordEvent(ctx context.Context, req Request) error {
	if err := validateRequest(req); err != nil {
		return err
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO `+s.table("risk_events")+` (tenant_id, user_id, ip, device_id, scene, amount_minor, currency, occurred_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		req.TenantID, req.UserID, req.IP, req.DeviceID, req.Scene, req.AmountMinor, req.Currency, s.clock.Now().UTC(),
	); err != nil {
		return fmt.Errorf("risk: record event: %w", err)
	}
	return nil
}
