// Package withdraw implements the M1 withdrawal slice: create a withdrawal
// order and freeze the funds. Refund (unfreeze) is in refund.go.
package withdraw

import (
	"context"
	"errors"
	"fmt"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"
)

type Store struct {
	pool *pgxpool.Pool
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// CreateWithdrawalOrder idempotently creates a pending (status=1) withdrawal
// order and freezes amountMinor from available into frozen. It enforces the
// 13 号文档 invariants: positive amount, fee < amount, verified payee, and
// sufficient available balance (WDR-002: freeze failure → no order).
func (s *Store) CreateWithdrawalOrder(ctx context.Context, lg *ledger.Store, tenantID, userID, payeeID, currency string, amountMinor, feeMinor int64, idempotencyKey string) (string, error) {
	if amountMinor <= 0 {
		return "", errors.New("withdraw: amount_minor must be positive")
	}
	if feeMinor >= amountMinor {
		return "", errors.New("withdraw: fee must be less than amount")
	}

	// Idempotency: same (tenant, key) returns the original order without a
	// second freeze.
	var existingID string
	err := s.pool.QueryRow(ctx, `
		SELECT id FROM withdrawal_orders WHERE tenant_id = $1 AND idempotency_key = $2`,
		tenantID, idempotencyKey).Scan(&existingID)
	if err == nil {
		return existingID, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("withdraw: find existing: %w", err)
	}

	// Payee must exist, belong to the user, and be verified.
	var verified bool
	err = s.pool.QueryRow(ctx, `
		SELECT verified FROM payee_accounts WHERE id = $1 AND tenant_id = $2 AND user_id = $3`,
		payeeID, tenantID, userID).Scan(&verified)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errors.New("withdraw: payee not found")
	}
	if err != nil {
		return "", fmt.Errorf("withdraw: payee: %w", err)
	}
	if !verified {
		return "", errors.New("withdraw: payee not verified")
	}

	// Balance check + freeze (available -> frozen on the same account).
	walletID, err := lg.CreateAccount(ctx, tenantID, userID, currency)
	if err != nil {
		return "", fmt.Errorf("withdraw: ensure wallet: %w", err)
	}
	available, _, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil {
		return "", fmt.Errorf("withdraw: balance: %w", err)
	}
	if available < amountMinor {
		return "", errors.New("withdraw: insufficient balance")
	}

	if _, err := lg.Post(ctx, ledger.PostParams{
		TenantID:     tenantID,
		JournalNo:    "withdraw:" + idempotencyKey,
		BizType:      "withdraw",
		BizRef:       idempotencyKey,
		Currency:     currency,
		OperatorType: 2,
		OperatorID:   userID,
		Entries: []ledger.Entry{
			{AccountID: walletID, Bucket: 1, Direction: "D", Amount: amountMinor}, // available down
			{AccountID: walletID, Bucket: 2, Direction: "C", Amount: amountMinor}, // frozen up
		},
	}); err != nil {
		return "", fmt.Errorf("withdraw: freeze: %w", err)
	}

	id := ulid.Make().String()
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO withdrawal_orders (id, tenant_id, user_id, payee_id, amount_minor, fee_minor, currency, status, idempotency_key)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 1, $8)`,
		id, tenantID, userID, payeeID, amountMinor, feeMinor, currency, idempotencyKey); err != nil {
		return "", fmt.Errorf("withdraw: insert order: %w", err)
	}
	return id, nil
}
