// Package agent manages agent hierarchy and commission settlement.
package agent

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

// CommissionSource supplies vetted turnover and NGR aggregates for a period.
// Implementations must exclude internal agent betting and risk-flagged users.
type CommissionSource interface {
	Aggregate(ctx context.Context, tenantID, agentID, period string) (PeriodTotals, error)
}

// PeriodTotals contains the two supported commission bases in minor units.
type PeriodTotals struct {
	TurnoverMinor int64
	NGRMinor      int64
	Currency      string
}

// Store owns agent state for one tenant.
type Store struct {
	pool     *pgxpool.Pool
	betsPool *pgxpool.Pool
	tenantID string
	source   CommissionSource
}

// NewStore creates a tenant-scoped agent store.
func NewStore(pool *pgxpool.Pool, tenantID string, source CommissionSource) *Store {
	return NewStoreWithBets(pool, nil, tenantID, source)
}

// NewStoreWithBets creates an agent store with a separate game bets pool for monthly reads.
func NewStoreWithBets(pool, betsPool *pgxpool.Pool, tenantID string, source CommissionSource) *Store {
	return &Store{pool: pool, betsPool: betsPool, tenantID: tenantID, source: source}
}
