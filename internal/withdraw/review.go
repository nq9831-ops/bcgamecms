package withdraw

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

type ReviewInput struct {
	TenantID     string
	WithdrawalID string
	UserID       string
	PayeeID      string
	Currency     string
	AmountMinor  int64
	FeeMinor     int64
}

type ReviewResult struct {
	Approved   bool
	ReasonCode string
	Note       string
}

type Reviewer interface {
	Review(ctx context.Context, in ReviewInput) (ReviewResult, error)
}

type AllowReviewer struct{}

func (AllowReviewer) Review(context.Context, ReviewInput) (ReviewResult, error) {
	return ReviewResult{Approved: true}, nil
}

func (s *Store) ApproveWithdrawal(ctx context.Context, tenantID, orderID, operatorID string, reviewer Reviewer) error {
	if strings.TrimSpace(tenantID) == "" || strings.TrimSpace(operatorID) == "" {
		return errors.New("withdraw: tenant_id and operator_id are required")
	}
	if reviewer == nil {
		reviewer = AllowReviewer{}
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("withdraw: begin approval: %w", err)
	}
	defer tx.Rollback(ctx)

	var (
		userID, payeeID, currency string
		amount, fee               int64
		status                    int16
	)
	err = tx.QueryRow(ctx, `
		SELECT user_id, payee_id, currency, amount_minor, fee_minor, status
		FROM withdrawal_orders WHERE id = $1 AND tenant_id = $2 FOR UPDATE`,
		orderID, tenantID).Scan(&userID, &payeeID, &currency, &amount, &fee, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New("withdraw: order not found")
	}
	if err != nil {
		return fmt.Errorf("withdraw: load order for approval: %w", err)
	}
	if status == 3 {
		return tx.Commit(ctx)
	}
	if status != 1 && status != 2 {
		return fmt.Errorf("withdraw: order cannot be approved from status %d", status)
	}
	var payeeActive bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM payee_accounts
			WHERE id=$1 AND tenant_id=$2 AND user_id=$3 AND status=1 AND verified
		)`, payeeID, tenantID, userID).Scan(&payeeActive); err != nil {
		return fmt.Errorf("withdraw: revalidate approval payee: %w", err)
	}
	if !payeeActive {
		return ErrPayeeNotFound
	}

	decision, err := reviewer.Review(ctx, ReviewInput{
		TenantID: tenantID, WithdrawalID: orderID, UserID: userID, PayeeID: payeeID,
		Currency: currency, AmountMinor: amount, FeeMinor: fee,
	})
	if err != nil {
		return fmt.Errorf("withdraw: review: %w", err)
	}
	if !decision.Approved {
		return fmt.Errorf("withdraw: review rejected: %s", decision.ReasonCode)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO withdrawal_approvals (withdrawal_id, step, operator_id, action, reason_code, note)
		VALUES ($1, 1, $2, 'approve', $3, $4)
		ON CONFLICT (withdrawal_id, step, operator_id) DO NOTHING`,
		orderID, operatorID, decision.ReasonCode, decision.Note); err != nil {
		return fmt.Errorf("withdraw: record approval: %w", err)
	}
	tag, err := tx.Exec(ctx, `
		UPDATE withdrawal_orders SET status = 3, approved_at = now()
		WHERE id = $1 AND tenant_id = $2 AND status IN (1, 2)`, orderID, tenantID)
	if err != nil {
		return fmt.Errorf("withdraw: mark approved: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errors.New("withdraw: order left review state concurrently")
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("withdraw: commit approval: %w", err)
	}
	return nil
}
