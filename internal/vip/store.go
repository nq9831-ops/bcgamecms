// Package vip manages VIP tier evaluation and rebates.
package vip

import "github.com/jackc/pgx/v5/pgxpool"

// Store owns VIP state for one tenant.
type Store struct {
	pool     *pgxpool.Pool
	tenantID string
}

// NewStore creates a tenant-scoped VIP store.
func NewStore(pool *pgxpool.Pool, tenantID string) *Store {
	return &Store{pool: pool, tenantID: tenantID}
}
