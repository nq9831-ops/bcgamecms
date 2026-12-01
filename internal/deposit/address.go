package deposit

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"
)

// ErrNoAddress means the collection address pool has no free address left.
// Callers must reject the deposit instead of reusing a bound address.
var ErrNoAddress = errors.New("deposit: no free collection address available")

var (
	// ErrAddressImportForbidden means no explicit grant exists for the actor and tenant.
	ErrAddressImportForbidden = errors.New("deposit: address import permission denied")
	// ErrAddressOwned means another tenant already owns an address in the batch.
	ErrAddressOwned = errors.New("deposit: collection address is already owned by another tenant")
)

// ImportAddresses loads offline-generated collection addresses into the pool.
// This is the trusted store primitive; operator requests must use ImportAddressesAsOperator.
// The platform never holds private keys: addresses are produced by an offline
// tool or hardware wallet and only their public form is stored here.
//
// Re-importing a batch skips addresses already owned by the tenant on that
// chain. A blank chain/address or an address owned by another tenant rejects
// the entire batch.
func (s *Store) ImportAddresses(ctx context.Context, tenantID, chain string, addresses []string, sourceRef string) (int, error) {
	return s.importAddresses(ctx, tenantID, chain, addresses, sourceRef, "")
}

// ImportAddressesAsOperator requires an explicit actor/tenant grant and records
// the batch result in the same transaction as the address inserts.
func (s *Store) ImportAddressesAsOperator(ctx context.Context, actor, tenantID, chain string, addresses []string, sourceRef string) (int, error) {
	if strings.TrimSpace(actor) == "" || strings.TrimSpace(tenantID) == "" {
		return 0, ErrAddressImportForbidden
	}
	if len(addresses) == 0 {
		return 0, errors.New("deposit: address import batch is empty")
	}
	return s.importAddresses(ctx, tenantID, chain, addresses, sourceRef, actor)
}

func (s *Store) importAddresses(ctx context.Context, tenantID, chain string, addresses []string, sourceRef, actor string) (int, error) {
	chain = normalizeCollectionChain(chain)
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

	if actor != "" {
		// Check the grant before writes. Keep this read-only so the service
		// credential does not need permission to manage its own grants.
		var granted bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM deposit_address_import_grants
			WHERE actor = $1 AND tenant_id = $2)`, actor, tenantID).Scan(&granted); err != nil {
			return 0, fmt.Errorf("deposit: check address import grant: %w", err)
		}
		if !granted {
			return 0, ErrAddressImportForbidden
		}
	}

	// A consistent lock order prevents overlapping batches from deadlocking.
	sort.Strings(cleaned)
	imported := 0
	var importedAddresses []string
	if actor != "" {
		importedAddresses = make([]string, 0, len(cleaned))
	}
	for _, address := range cleaned {
		tag, err := tx.Exec(ctx, `
			INSERT INTO deposit_addresses (id, tenant_id, chain, address, source_ref)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (chain, address) DO NOTHING`,
			ulid.Make().String(), tenantID, chain, address, sourceRef)
		if err != nil {
			return 0, fmt.Errorf("deposit: import address %q: %w", address, err)
		}
		if tag.RowsAffected() != 0 {
			imported++
			if actor != "" {
				importedAddresses = append(importedAddresses, address)
			}
			continue
		}
		// The insert waits for a concurrent owner to commit. A separate
		// statement can then see that owner at READ COMMITTED.
		var owner string
		if err := tx.QueryRow(ctx, `SELECT tenant_id FROM deposit_addresses WHERE chain = $1 AND address = $2`,
			chain, address).Scan(&owner); err != nil {
			return 0, fmt.Errorf("deposit: look up address owner: %w", err)
		}
		if owner != tenantID {
			return 0, fmt.Errorf("%w: %q", ErrAddressOwned, address)
		}
	}
	if actor != "" {
		if _, err := tx.Exec(ctx, `INSERT INTO deposit_address_import_audits
			(id, actor, tenant_id, chain, source_ref, addresses, imported_addresses, imported_count, skipped_count)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
			ulid.Make().String(), actor, tenantID, chain, sourceRef, cleaned, importedAddresses, imported, len(cleaned)-imported); err != nil {
			return 0, fmt.Errorf("deposit: write address import audit: %w", err)
		}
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

	// Serialize against order closure when there is a persisted order. Keep
	// supporting standalone allocation by order ID, which has no order FK.
	var orderTenant string
	var orderStatus int16
	err = tx.QueryRow(ctx, `SELECT tenant_id, status FROM deposit_orders WHERE id = $1 FOR UPDATE`, orderID).
		Scan(&orderTenant, &orderStatus)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("deposit: lock order for allocation: %w", err)
	}
	if err == nil && orderTenant != tenantID {
		return "", ErrNoAddress
	}
	chain = normalizeCollectionChain(chain)
	address, err := boundAddress(ctx, tx, tenantID, chain, orderID)
	if errors.Is(err, ErrNoAddress) && orderStatus != 6 {
		address, err = allocateFreeAddress(ctx, tx, tenantID, chain, orderID)
	}
	if err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("deposit: commit address allocation: %w", err)
	}
	return address, nil
}

func normalizeCollectionChain(chain string) string {
	return strings.ToLower(strings.TrimSpace(chain))
}

func boundAddress(ctx context.Context, tx pgx.Tx, tenantID, chain, orderID string) (string, error) {
	var address string
	err := tx.QueryRow(ctx, `
		SELECT address FROM deposit_addresses WHERE tenant_id = $1 AND chain = $2 AND order_id = $3`,
		tenantID, chain, orderID).Scan(&address)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNoAddress
	}
	if err != nil {
		return "", fmt.Errorf("deposit: load bound address: %w", err)
	}
	return address, nil
}

func allocateFreeAddress(ctx context.Context, tx pgx.Tx, tenantID, chain, orderID string) (string, error) {
	var address string
	err := tx.QueryRow(ctx, `
		WITH candidate AS (
			SELECT id FROM deposit_addresses
			WHERE tenant_id = $1 AND chain = $2 AND status = 1 AND order_id IS NULL
			ORDER BY created_at, id
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		UPDATE deposit_addresses AS a SET status = 2, order_id = $3, assigned_at = now()
		FROM candidate WHERE a.id = candidate.id
		RETURNING a.address`, tenantID, chain, orderID).Scan(&address)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNoAddress
	}
	if err != nil {
		return "", fmt.Errorf("deposit: bind free address: %w", err)
	}
	return address, nil
}
