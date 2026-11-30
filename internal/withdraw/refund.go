package withdraw

import (
	"context"
	"errors"
	"fmt"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
)

// RefundLedger is the ledger surface needed to reject a withdrawal.
type RefundLedger interface {
	CreateAccount(ctx context.Context, tenantID, userID, currency string) (int64, error)
	Post(ctx context.Context, params ledger.PostParams) (int64, error)
	JournalExists(ctx context.Context, journalNo string) (bool, error)
}

// RejectWithdrawal rejects a pending withdrawal and returns the frozen funds
// to available (WDR-002: 失败/拒绝解冻). Only status=1 (待审) is rejectable
// in this slice.
func (s *Store) RejectWithdrawal(ctx context.Context, lg RefundLedger, tenantID, orderID, rejectCode, rejectNote string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("withdraw: begin rejection: %w", err)
	}
	defer tx.Rollback(ctx)

	var (
		userID   string
		amount   int64
		currency string
		status   int16
	)
	err = tx.QueryRow(ctx, `
		SELECT user_id, amount_minor, currency, status
		FROM withdrawal_orders WHERE id = $1 AND tenant_id = $2 FOR UPDATE`,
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
	// Unfreeze: frozen -> available. The ledger commit can succeed even when
	// its response is lost, so resolve that ambiguity before rolling back the
	// order status. A retry is also safe because Post is journal-idempotent.
	journalNo := "withdraw-refund:" + orderID
	if _, err := lg.Post(ctx, ledger.PostParams{
		TenantID:     tenantID,
		JournalNo:    journalNo,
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
		refunded, checkErr := lg.JournalExists(ctx, journalNo)
		if checkErr != nil {
			return fmt.Errorf("withdraw: unfreeze: %v (check refund state: %w)", err, checkErr)
		}
		if !refunded {
			return fmt.Errorf("withdraw: unfreeze: %w", err)
		}
	}

	tag, err := tx.Exec(ctx, `
		UPDATE withdrawal_orders SET status = 8, reject_code = $3, reject_note = $4
		WHERE id = $1 AND tenant_id = $2 AND status = 1`,
		orderID, tenantID, rejectCode, rejectNote)
	if err != nil {
		return fmt.Errorf("withdraw: mark rejected: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errors.New("withdraw: order already processed")
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("withdraw: commit rejection: %w", err)
	}
	return nil
}

// FailWithdrawal returns a failed withdrawal to available. Before capture it
// releases frozen funds; after capture it reverses the in-transit journal. An
// unknown or successful channel payout cannot be refunded automatically.
func (s *Store) FailWithdrawal(ctx context.Context, lg *ledger.Store, tenantID, orderID, failCode, failNote string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("withdraw: begin failure: %w", err)
	}
	defer tx.Rollback(ctx)

	var (
		userID   string
		amount   int64
		currency string
		status   int16
	)
	err = tx.QueryRow(ctx, `
		SELECT user_id, amount_minor, currency, status
		FROM withdrawal_orders WHERE id = $1 AND tenant_id = $2 FOR UPDATE`,
		orderID, tenantID).Scan(&userID, &amount, &currency, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New("withdraw: order not found")
	}
	if err != nil {
		return fmt.Errorf("withdraw: load order: %w", err)
	}
	if status == 7 {
		return tx.Commit(ctx)
	}
	if status != 1 && status != 4 {
		return errors.New("withdraw: order not in refundable status")
	}

	captured, err := lg.JournalExists(ctx, "withdraw-capture:"+orderID)
	if err != nil {
		return fmt.Errorf("withdraw: check capture state: %w", err)
	}
	if status == 4 && captured {
		var attemptStatus int16
		if err := tx.QueryRow(ctx, `
			SELECT status FROM payout_attempts
			WHERE withdrawal_id = $1 ORDER BY attempt_no DESC LIMIT 1`, orderID).Scan(&attemptStatus); err != nil {
			if !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("withdraw: load payout attempt: %w", err)
			}
		} else if attemptStatus != PayoutFailed {
			return errors.New("withdraw: captured payout has no definitive channel failure")
		}
	}

	walletID, err := lg.CreateAccount(ctx, tenantID, userID, currency)
	if err != nil {
		return fmt.Errorf("withdraw: ensure wallet: %w", err)
	}
	entries := []ledger.Entry{
		{AccountID: walletID, Bucket: 2, Direction: "D", Amount: amount},
		{AccountID: walletID, Bucket: 1, Direction: "C", Amount: amount},
	}
	if captured {
		transitID, err := lg.EnsurePlatformAccount(ctx, tenantID, "CHANNEL_IN_TRANSIT", currency)
		if err != nil {
			return fmt.Errorf("withdraw: ensure transit account: %w", err)
		}
		entries[0] = ledger.Entry{AccountID: transitID, Bucket: 1, Direction: "D", Amount: amount}
	}
	if _, err := lg.Post(ctx, ledger.PostParams{
		TenantID:     tenantID,
		JournalNo:    "withdraw-fail:" + orderID,
		BizType:      "withdraw",
		BizRef:       orderID,
		Currency:     currency,
		OperatorType: 3,
		OperatorID:   "admin",
		Memo:         failNote,
		Entries:      entries,
	}); err != nil {
		return fmt.Errorf("withdraw: refund: %w", err)
	}

	tag, err := tx.Exec(ctx, `
		UPDATE withdrawal_orders SET status = 7, reject_code = $3, reject_note = $4
		WHERE id = $1 AND tenant_id = $2 AND status IN (1, 4)`,
		orderID, tenantID, failCode, failNote)
	if err != nil {
		return fmt.Errorf("withdraw: mark refunded: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errors.New("withdraw: order already processed")
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("withdraw: commit refund: %w", err)
	}
	return nil
}
