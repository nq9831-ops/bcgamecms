package deposit

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/oklog/ulid/v2"
)

// ErrCheckpointInvalid marks a malformed (height, hash) checkpoint. The admin
// route maps it to 400 so operators see exactly which field failed policy.
var ErrCheckpointInvalid = errors.New("deposit: invalid chain checkpoint")

// blockHashPattern is the canonical 0x + 64 hex form the TRON node reports for
// block ids (the prefix is case-tolerant; the value is stored lowercased).
// Anything else cannot be matched against the scanner's parent-hash
// comparison, so the checkpoint is refused.
var blockHashPattern = regexp.MustCompile(`^0[xX][0-9a-fA-F]{64}$`)

// NormalizeBlockHash validates the canonical block-hash form and lowercases it
// for storage. The scanner compares parent hashes case-insensitively, but one
// stored representation keeps cursor audits and diffs readable.
func NormalizeBlockHash(hash string) (string, error) {
	hash = strings.TrimSpace(hash)
	if !blockHashPattern.MatchString(hash) {
		return "", fmt.Errorf("%w: hash must be 0x plus 64 hex characters", ErrCheckpointInvalid)
	}
	return strings.ToLower(hash), nil
}

// SetChainCheckpointAsOperator records the verified (height, hash) block id the
// scanner must continue from. It reuses the address-import authorization model
// (an explicit (actor, tenant_id) grant, no wildcards) and writes the audit row
// in the same transaction as the cursor upsert, so a cursor can never exist
// without its operator trail.
//
// A missing cursor row is created (overwrite=false); an existing row is
// overwritten in place (overwrite=true), which is the operator's tool for
// rewinding or re-anchoring a tenant's scan position with ledger evidence.
func (s *Store) SetChainCheckpointAsOperator(ctx context.Context, actor, tenantID, chain string, height int64, hash, sourceRef string) (bool, error) {
	if strings.TrimSpace(actor) == "" || strings.TrimSpace(tenantID) == "" {
		return false, ErrAddressImportForbidden
	}
	// Exact match, like the import route: the stored chain must be the canonical
	// lowercase form so cursor, heartbeat and address rows share one key.
	if chain != ChainTRC20 {
		return false, fmt.Errorf("%w: chain must be %s", ErrCheckpointInvalid, ChainTRC20)
	}
	if height <= 0 {
		return false, fmt.Errorf("%w: height must be positive", ErrCheckpointInvalid)
	}
	normalized, err := NormalizeBlockHash(hash)
	if err != nil {
		return false, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("deposit: begin chain checkpoint: %w", err)
	}
	defer tx.Rollback(ctx)

	var granted bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM deposit_address_import_grants
		WHERE actor = $1 AND tenant_id = $2)`, actor, tenantID).Scan(&granted); err != nil {
		return false, fmt.Errorf("deposit: check chain checkpoint grant: %w", err)
	}
	if !granted {
		return false, ErrAddressImportForbidden
	}

	var inserted bool
	if err := tx.QueryRow(ctx, `
		INSERT INTO chain_scan_cursors (tenant_id, chain, last_block, last_block_hash, updated_at)
		VALUES ($1, $2, $3, $4, now())
		ON CONFLICT (tenant_id, chain) DO UPDATE
		SET last_block = EXCLUDED.last_block, last_block_hash = EXCLUDED.last_block_hash, updated_at = now()
		RETURNING (xmax = 0)`, tenantID, chain, height, normalized).Scan(&inserted); err != nil {
		return false, fmt.Errorf("deposit: upsert chain cursor: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO chain_checkpoint_audits
		(id, actor, tenant_id, chain, height, hash, source_ref, overwrite)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		ulid.Make().String(), actor, tenantID, chain, height, normalized, sourceRef, !inserted); err != nil {
		return false, fmt.Errorf("deposit: write chain checkpoint audit: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("deposit: commit chain checkpoint: %w", err)
	}
	return !inserted, nil
}
