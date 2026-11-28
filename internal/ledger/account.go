package ledger

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// CreateAccount idempotently creates a user's primary wallet account
// (owner_type=1, kind=1, subject=USER_WALLET) with a zero balance. Repeating
// the call for the same (tenant, user, currency) returns the same account id.
func (s *Store) CreateAccount(ctx context.Context, tenantID, userID, currency string) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("ledger: begin: %w", err)
	}
	defer tx.Rollback(ctx)

	var id int64
	err = tx.QueryRow(ctx, `
		INSERT INTO ledger_accounts (tenant_id, owner_type, user_id, currency, kind, subject, normal_side)
		VALUES ($1, 1, $2, $3, 1, 'USER_WALLET', 'C')
		ON CONFLICT (tenant_id, user_id, currency, kind) WHERE owner_type = 1 DO NOTHING
		RETURNING id`,
		tenantID, userID, currency).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		// Already exists: read the existing id and return without touching balance.
		if err := tx.QueryRow(ctx, `
			SELECT id FROM ledger_accounts
			WHERE tenant_id = $1 AND user_id = $2 AND currency = $3 AND kind = 1 AND owner_type = 1`,
			tenantID, userID, currency).Scan(&id); err != nil {
			return 0, fmt.Errorf("ledger: find existing account: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return 0, fmt.Errorf("ledger: commit: %w", err)
		}
		return id, nil
	}
	if err != nil {
		return 0, fmt.Errorf("ledger: insert account: %w", err)
	}

	if _, err := tx.Exec(ctx, `INSERT INTO account_balances (account_id) VALUES ($1)`, id); err != nil {
		return 0, fmt.Errorf("ledger: insert balance: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("ledger: commit: %w", err)
	}
	return id, nil
}

// JournalExists reports whether a journal with the given number has committed.
// The idempotency row and journal commit atomically, so this is the ground
// truth for resolving an ambiguous posting error across schema boundaries.
func (s *Store) JournalExists(ctx context.Context, journalNo string) (bool, error) {
	var exists bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM ledger_idempotency
			WHERE journal_no = $1 AND journal_id IS NOT NULL)`, journalNo).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("ledger: journal exists: %w", err)
	}
	return exists, nil
}

// GetBalance returns the four balance buckets for an account.
func (s *Store) GetBalance(ctx context.Context, accountID int64) (available, frozen, pending, bonusLocked int64, err error) {
	err = s.pool.QueryRow(ctx, `
		SELECT available_minor, frozen_minor, pending_minor, bonus_locked_minor
		FROM account_balances WHERE account_id = $1`, accountID).
		Scan(&available, &frozen, &pending, &bonusLocked)
	if err != nil {
		return 0, 0, 0, 0, fmt.Errorf("ledger: get balance: %w", err)
	}
	return available, frozen, pending, bonusLocked, nil
}
