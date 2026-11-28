package ledger

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestNewStoreSetsPool(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), accountDSN)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)

	s := NewStore(pool)
	if s.pool != pool {
		t.Fatalf("NewStore did not set pool: got %p want %p", s.pool, pool)
	}
}
