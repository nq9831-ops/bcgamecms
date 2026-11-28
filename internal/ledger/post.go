// Package ledger implements the M0 double-entry posting slice. Each Post runs
// in a single transaction; debit/credit balance is enforced by the deferred
// constraint trigger in the migration, not by application arithmetic.
package ledger

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5/pgxpool"
)

type Entry struct {
	AccountID int64
	Bucket    int16  // 1 available, 2 frozen, 3 pending, 4 bonus_locked
	Direction string // "D" or "C"
	Amount    int64  // positive minor units
}

type PostParams struct {
	TenantID     string
	JournalNo    string
	BizType      string
	BizRef       string
	Currency     string
	OperatorType int16
	OperatorID   string
	Memo         string
	Entries      []Entry
}

type Store struct {
	pool *pgxpool.Pool
}

// Post records a balanced journal. A repeated JournalNo returns the original
// journal id without writing new rows. The idempotency claim and journal share
// one transaction, so an idempotency row exists iff its journal committed.
func (s *Store) Post(ctx context.Context, p PostParams) (int64, error) {
	if len(p.Entries) == 0 {
		return 0, errors.New("ledger: no entries")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("ledger: begin: %w", err)
	}
	defer tx.Rollback(ctx)

	// 1. Idempotency claim.
	tag, err := tx.Exec(ctx, `
		INSERT INTO ledger_idempotency (journal_no, tenant_id) VALUES ($1, $2)
		ON CONFLICT (journal_no) DO NOTHING`, p.JournalNo, p.TenantID)
	if err != nil {
		return 0, fmt.Errorf("ledger: idempotency claim: %w", err)
	}
	if tag.RowsAffected() == 0 {
		var id int64
		if err := tx.QueryRow(ctx, `SELECT journal_id FROM ledger_idempotency WHERE journal_no = $1`, p.JournalNo).Scan(&id); err != nil {
			return 0, fmt.Errorf("ledger: idempotency lookup: %w", err)
		}
		return id, nil
	}

	// 2. Lock accounts in a stable order and confirm every entry belongs to
	//    the same tenant (cross-tenant or missing accounts are rejected here).
	ids := make([]int64, 0, len(p.Entries))
	seen := make(map[int64]bool, len(p.Entries))
	for _, e := range p.Entries {
		if !seen[e.AccountID] {
			seen[e.AccountID] = true
			ids = append(ids, e.AccountID)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	rows, err := tx.Query(ctx, `
		SELECT id, normal_side FROM ledger_accounts
		WHERE id = ANY($1::bigint[]) AND tenant_id = $2
		ORDER BY id
		FOR UPDATE`, ids, p.TenantID)
	if err != nil {
		return 0, fmt.Errorf("ledger: lock accounts: %w", err)
	}
	locked := make(map[int64]string, len(ids))
	for rows.Next() {
		var id int64
		var normal string
		if err := rows.Scan(&id, &normal); err != nil {
			rows.Close()
			return 0, fmt.Errorf("ledger: scan account: %w", err)
		}
		locked[id] = normal
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("ledger: iterate accounts: %w", err)
	}
	for _, e := range p.Entries {
		if _, ok := locked[e.AccountID]; !ok {
			return 0, errors.New("ledger: entry references missing or cross-tenant account")
		}
	}

	// 3. Insert the journal header (amount_minor is the debit total).
	var debitTotal int64
	for _, e := range p.Entries {
		if e.Direction == "D" {
			debitTotal += e.Amount
		}
	}
	if debitTotal <= 0 {
		return 0, errors.New("ledger: journal must contain a debit entry")
	}
	var journalID int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO ledger_journals
			(journal_no, tenant_id, biz_type, biz_ref, currency, amount_minor, operator_type, operator_id, memo)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING id`,
		p.JournalNo, p.TenantID, p.BizType, p.BizRef, p.Currency, debitTotal, p.OperatorType, p.OperatorID, p.Memo,
	).Scan(&journalID); err != nil {
		return 0, fmt.Errorf("ledger: insert journal: %w", err)
	}

	// 4. Post each line and move the matching balance bucket. Balance moves
	//    up when direction equals the account's normal side, down otherwise.
	for _, e := range p.Entries {
		normal := locked[e.AccountID]
		if _, err := tx.Exec(ctx, `
			INSERT INTO ledger_postings (journal_id, account_id, bucket, direction, amount_minor)
			VALUES ($1,$2,$3,$4,$5)`,
			journalID, e.AccountID, e.Bucket, e.Direction, e.Amount); err != nil {
			return 0, fmt.Errorf("ledger: insert posting: %w", err)
		}
		delta := e.Amount
		if e.Direction != normal {
			delta = -e.Amount
		}
		if _, err := tx.Exec(ctx, `
			UPDATE account_balances SET
				available_minor    = available_minor    + CASE WHEN $2 = 1 THEN $3 ELSE 0 END,
				frozen_minor       = frozen_minor       + CASE WHEN $2 = 2 THEN $3 ELSE 0 END,
				pending_minor      = pending_minor      + CASE WHEN $2 = 3 THEN $3 ELSE 0 END,
				bonus_locked_minor = bonus_locked_minor + CASE WHEN $2 = 4 THEN $3 ELSE 0 END,
				version = version + 1,
				updated_at = now()
			WHERE account_id = $1`,
			e.AccountID, e.Bucket, delta); err != nil {
			return 0, fmt.Errorf("ledger: update balance: %w", err)
		}
	}

	// 5. Link the claim to the journal and commit. The deferred
	//    assert_journal_balanced trigger fires here and rejects any imbalance.
	if _, err := tx.Exec(ctx, `UPDATE ledger_idempotency SET journal_id = $1 WHERE journal_no = $2`, journalID, p.JournalNo); err != nil {
		return 0, fmt.Errorf("ledger: link idempotency: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("ledger: commit: %w", err)
	}
	return journalID, nil
}
