package withdraw

import (
	"context"
	"errors"
	"fmt"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
)

// RejectWithdrawal rejects a pending withdrawal and returns the frozen funds
// to available (WDR-002: 失败/拒绝解冻). Only status=1 (待审) is rejectable
// in this slice.
func (s *Store) RejectWithdrawal(ctx context.Context, lg *ledger.Store, tenantID, orderID, rejectCode, rejectNote string) error {
	var (
		userID   string
		amount   int64
		currency string
		status   int16
	)
	err := s.pool.QueryRow(ctx, `
		SELECT user_id, amount_minor, currency, status
		FROM withdrawal_orders WHERE id = $1 AND tenant_id = $2`,
		orderID, tenantID).Scan(&userID, &amount, &currency, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New("withdraw: order not found")
	}
	if err != nil {
		return fmt.Errorf("withdraw: load order: %w", err)
	}
	if status != 1 {
		return errors.New("withdraw: only pending orders can be rejected")
	}

	walletID, err := lg.CreateAccount(ctx, tenantID, userID, currency)
	if err != nil {
		return fmt.Errorf("withdraw: ensure wallet: %w", err)
	}
	// Unfreeze: frozen -> available.
	if _, err := lg.Post(ctx, ledger.PostParams{
		TenantID:     tenantID,
		JournalNo:    "withdraw-refund:" + orderID,
		BizType:      "withdraw",
		BizRef:       orderID,
		Currency:     currency,
		OperatorType: 3,
		OperatorID:   "admin",
		Entries: []ledger.Entry{
			{AccountID: walletID, Bucket: 2, Direction: "D", Amount: amount}, // frozen down
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: amount}, // available up
		},
	}); err != nil {
		return fmt.Errorf("withdraw: unfreeze: %w", err)
	}

	tag, err := s.pool.Exec(ctx, `
		UPDATE withdrawal_orders SET status = 8, reject_code = $3, reject_note = $4
		WHERE id = $1 AND tenant_id = $2 AND status = 1`,
		orderID, tenantID, rejectCode, rejectNote)
	if err != nil {
		return fmt.Errorf("withdraw: mark rejected: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errors.New("withdraw: order already processed")
	}
	return nil
}

// FailWithdrawal refunds a withdrawal whose payout failed (13 号文档底线:
// 打款失败必须原路退回). It handles status=1 (待审) and 4 (打款中), unfreezes
// the funds back to available, and transitions to 7 (已退回).
func (s *Store) FailWithdrawal(ctx context.Context, lg *ledger.Store, tenantID, orderID, failCode, failNote string) error {
	var (
		userID   string
		amount   int64
		currency string
		status   int16
	)
	err := s.pool.QueryRow(ctx, `
		SELECT user_id, amount_minor, currency, status
		FROM withdrawal_orders WHERE id = $1 AND tenant_id = $2`,
		orderID, tenantID).Scan(&userID, &amount, &currency, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New("withdraw: order not found")
	}
	if err != nil {
		return fmt.Errorf("withdraw: load order: %w", err)
	}
	if status != 1 && status != 4 {
		return errors.New("withdraw: order not in refundable status")
	}

	walletID, err := lg.CreateAccount(ctx, tenantID, userID, currency)
	if err != nil {
		return fmt.Errorf("withdraw: ensure wallet: %w", err)
	}
	if _, err := lg.Post(ctx, ledger.PostParams{
		TenantID:     tenantID,
		JournalNo:    "withdraw-fail:" + orderID,
		BizType:      "withdraw",
		BizRef:       orderID,
		Currency:     currency,
		OperatorType: 3,
		OperatorID:   "admin",
		Entries: []ledger.Entry{
			{AccountID: walletID, Bucket: 2, Direction: "D", Amount: amount}, // frozen down
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: amount}, // available up
		},
	}); err != nil {
		return fmt.Errorf("withdraw: unfreeze: %w", err)
	}

	tag, err := s.pool.Exec(ctx, `
		UPDATE withdrawal_orders SET status = 7, reject_code = $3, reject_note = $4
		WHERE id = $1 AND tenant_id = $2 AND status IN (1, 4)`,
		orderID, tenantID, failCode, failNote)
	if err != nil {
		return fmt.Errorf("withdraw: mark refunded: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errors.New("withdraw: order already processed")
	}
	return nil
}
