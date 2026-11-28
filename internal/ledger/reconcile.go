package ledger

import (
	"context"
	"fmt"
)

// BalanceDiff is a mismatch between a user account's stored balance and the
// sum of its postings for one bucket. Reconciliation is read-only: it reports
// diffs and never mutates the ledger (14 号文档原则).
type BalanceDiff struct {
	AccountID int64
	Bucket    int16
	Expected  int64
	Actual    int64
}

// ReconcileUserBalances verifies INV-03 for owner_type=1 accounts: each
// bucket's stored balance must equal the sum of postings folded into that
// bucket. User wallets have normal_side 'C', so a credit increases the bucket
// and a debit decreases it.
func (s *Store) ReconcileUserBalances(ctx context.Context) ([]BalanceDiff, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT p.account_id, p.bucket, p.expected, b.actual
		FROM (
			SELECT account_id, bucket,
			       SUM(CASE WHEN direction = 'C' THEN amount_minor ELSE -amount_minor END) AS expected
			FROM ledger_postings
			GROUP BY account_id, bucket
		) p
		JOIN ledger_accounts la ON la.id = p.account_id AND la.owner_type = 1
		JOIN (
			SELECT account_id, 1::smallint AS bucket, available_minor AS actual FROM account_balances
			UNION ALL SELECT account_id, 2, frozen_minor FROM account_balances
			UNION ALL SELECT account_id, 3, pending_minor FROM account_balances
			UNION ALL SELECT account_id, 4, bonus_locked_minor FROM account_balances
		) b ON b.account_id = p.account_id AND b.bucket = p.bucket
		WHERE p.expected <> b.actual
		ORDER BY p.account_id, p.bucket`)
	if err != nil {
		return nil, fmt.Errorf("ledger: reconcile query: %w", err)
	}
	defer rows.Close()

	var diffs []BalanceDiff
	for rows.Next() {
		var d BalanceDiff
		if err := rows.Scan(&d.AccountID, &d.Bucket, &d.Expected, &d.Actual); err != nil {
			return nil, fmt.Errorf("ledger: reconcile scan: %w", err)
		}
		diffs = append(diffs, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ledger: reconcile rows: %w", err)
	}
	return diffs, nil
}
