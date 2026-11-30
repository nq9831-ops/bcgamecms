package deposit

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"
)

// ErrNoAddress means the collection address pool has no free address left.
// Callers must reject the deposit instead of reusing a bound address.
var ErrNoAddress = errors.New("deposit: no free collection address available")

// ImportAddresses loads offline-generated collection addresses into the pool.
// The platform never holds private keys: addresses are produced by an offline
// tool or hardware wallet and only their public form is stored here.
//
// Re-importing a batch is safe — addresses already present for the tenant and
// chain are skipped and not counted. A blank chain or address rejects the whole
// batch before anything is written.
func (s *Store) ImportAddresses(ctx context.Context, tenantID, chain string, addresses []string, sourceRef string) (int, error) {
	chain = strings.TrimSpace(chain)
	if chain == "" {
		return 0, errors.New("deposit: chain is required")
	}
	cleaned := make([]string, 0, len(addresses))
	for _, address := range addresses {
		address = strings.TrimSpace(address)
		if address == "" {
			return 0, errors.New("deposit: address must not be blank")
		}
		cleaned = append(cleaned, address)
	}
	if len(cleaned) == 0 {
		return 0, nil
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("deposit: begin address import: %w", err)
	}
	defer tx.Rollback(ctx)

	imported := 0
	for _, address := range cleaned {
		tag, err := tx.Exec(ctx, `
			INSERT INTO deposit_addresses (id, tenant_id, chain, address, source_ref)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (tenant_id, chain, address) DO NOTHING`,
			ulid.Make().String(), tenantID, chain, address, sourceRef)
		if err != nil {
			return 0, fmt.Errorf("deposit: import address %q: %w", address, err)
		}
		imported += int(tag.RowsAffected())
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("deposit: commit address import: %w", err)
	}
	return imported, nil
}

// AllocateAddress binds one free pool address to an order. The binding is
// one-way and permanent: an address is never recycled after its order closes,
// so a late transfer stays attributable to that order and lands in the diff
// pool instead of being credited to whoever holds the address next.
//
// Repeating the call for the same order returns the already-bound address.
// SKIP LOCKED keeps concurrent callers from claiming the same row; when the pool
// is exhausted the caller gets ErrNoAddress rather than a reused address.
func (s *Store) AllocateAddress(ctx context.Context, tenantID, chain, orderID string) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("deposit: begin address allocation: %w", err)
	}
	defer tx.Rollback(ctx)

	var bound string
	err = tx.QueryRow(ctx, `
		SELECT address FROM deposit_addresses WHERE tenant_id = $1 AND order_id = $2`,
		tenantID, orderID).Scan(&bound)
	if err == nil {
		if err := tx.Commit(ctx); err != nil {
			return "", fmt.Errorf("deposit: commit existing allocation: %w", err)
		}
		return bound, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("deposit: load bound address: %w", err)
	}

	var address string
	err = tx.QueryRow(ctx, `
		SELECT address FROM deposit_addresses
		WHERE tenant_id = $1 AND chain = $2 AND status = 1 AND order_id IS NULL
		ORDER BY created_at, id
		FOR UPDATE SKIP LOCKED
		LIMIT 1`, tenantID, chain).Scan(&address)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNoAddress
	}
	if err != nil {
		return "", fmt.Errorf("deposit: pick free address: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE deposit_addresses SET status = 2, order_id = $3, assigned_at = now()
		WHERE tenant_id = $1 AND address = $2 AND status = 1`,
		tenantID, address, orderID); err != nil {
		return "", fmt.Errorf("deposit: bind address: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("deposit: commit address allocation: %w", err)
	}
	return address, nil
}
