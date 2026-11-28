package ledger

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// EnsurePlatformAccount idempotently returns (creating if absent) a platform
// account (owner_type=2, kind=5) for the given subject and currency, with a
// zero-balance row.
func (s *Store) EnsurePlatformAccount(ctx context.Context, tenantID, subject, currency string) (int64, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `
		SELECT id FROM ledger_accounts
		WHERE tenant_id = $1 AND subject = $2 AND currency = $3 AND owner_type = 2`,
		tenantID, subject, currency).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("ledger: find platform account: %w", err)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("ledger: begin: %w", err)
	}
	defer tx.Rollback(ctx)

	err = tx.QueryRow(ctx, `
		INSERT INTO ledger_accounts (tenant_id, owner_type, currency, kind, subject, normal_side)
		VALUES ($1, 2, $2, 5, $3, (SELECT normal_side FROM chart_of_accounts WHERE subject = $3))
		ON CONFLICT (tenant_id, subject, currency) WHERE owner_type = 2 DO NOTHING
		RETURNING id`,
		tenantID, currency, subject).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		// Concurrent insert won; read the existing row.
		if err := tx.QueryRow(ctx, `
			SELECT id FROM ledger_accounts
			WHERE tenant_id = $1 AND subject = $2 AND currency = $3 AND owner_type = 2`,
			tenantID, subject, currency).Scan(&id); err != nil {
			return 0, fmt.Errorf("ledger: re-find platform account: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return 0, fmt.Errorf("ledger: commit: %w", err)
		}
		return id, nil
	}
	if err != nil {
		return 0, fmt.Errorf("ledger: insert platform account: %w", err)
	}

	if _, err := tx.Exec(ctx, `INSERT INTO account_balances (account_id) VALUES ($1)`, id); err != nil {
		return 0, fmt.Errorf("ledger: insert balance: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("ledger: commit: %w", err)
	}
	return id, nil
}
