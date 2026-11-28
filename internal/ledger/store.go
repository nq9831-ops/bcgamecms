package ledger

import "github.com/jackc/pgx/v5/pgxpool"

// NewStore returns a Store backed by pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}
