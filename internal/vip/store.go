// Package vip manages VIP tier evaluation and rebates.
package vip

import "github.com/jackc/pgx/v5/pgxpool"

// Store owns VIP state for one tenant.
type Store struct {
	pool     *pgxpool.Pool
	betsPool *pgxpool.Pool
	tenantID string
}

// NewStore creates a tenant-scoped VIP store without monthly growth support.
func NewStore(pool *pgxpool.Pool, tenantID string) *Store {
	return NewStoreWithBets(pool, nil, tenantID)
}

// NewStoreWithBets creates a tenant-scoped VIP store with an explicit game pool.
func NewStoreWithBets(pool, betsPool *pgxpool.Pool, tenantID string) *Store {
	return &Store{pool: pool, betsPool: betsPool, tenantID: tenantID}
}
