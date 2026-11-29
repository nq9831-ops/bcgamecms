package withdraw

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
)

const (
	PayoutPending   int16 = 1
	PayoutSucceeded int16 = 2
	PayoutFailed    int16 = 3
	PayoutUnknown   int16 = 4
)

type PayoutRequest struct {
	TenantID       string `json:"tenant_id"`
	WithdrawalID   string `json:"withdrawal_id"`
	PayeeID        string `json:"payee_id"`
	Currency       string `json:"currency"`
	AmountMinor    int64  `json:"amount_minor"`
	IdempotencyKey string `json:"idempotency_key"`
}

type PayoutResult struct {
	Status    int16  `json:"status"`
	Reference string `json:"reference"`
	ErrorCode string `json:"error_code"`
}

type PayoutAdapter interface {
	Submit(ctx context.Context, in PayoutRequest) (PayoutResult, error)
	Query(ctx context.Context, in PayoutRequest) (PayoutResult, error)
}

type PayoutAttempt struct {
	ID           int64     `json:"id"`
	WithdrawalID string    `json:"withdrawal_id"`
	Channel      string    `json:"channel"`
	AttemptNo    int16     `json:"attempt_no"`
	Status       int16     `json:"status"`
	Reference    string    `json:"reference"`
	ErrorCode    string    `json:"error_code"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// PayoutPendingOrder is a paying order that a scheduler can route to its
// configured channel. AmountMinor is the gross order amount; FeeMinor is
// deducted by payoutRequest when the provider is called.
type PayoutPendingOrder struct {
	ID          string    `json:"id"`
	TenantID    string    `json:"tenant_id"`
	Channel     string    `json:"channel"`
	Currency    string    `json:"currency"`
	AmountMinor int64     `json:"amount_minor"`
	FeeMinor    int64     `json:"fee_minor"`
	PayoutRef   string    `json:"payout_ref"`
	CreatedAt   time.Time `json:"created_at"`
}

type payoutOrder struct {
	tenantID  string
	userID    string
	payeeID   string
	currency  string
	amount    int64
	fee       int64
	status    int16
	channel   string
	payoutRef string
}

func payoutRequest(orderID, channel string, order payoutOrder) PayoutRequest {
	return PayoutRequest{
		TenantID: order.tenantID, WithdrawalID: orderID, PayeeID: order.payeeID,
		Currency: order.currency, AmountMinor: order.amount - order.fee,
		IdempotencyKey: fmt.Sprintf("withdraw-payout:%s:1", orderID),
	}
}

func (s *Store) StartPayout(ctx context.Context, lg *ledger.Store, adapter PayoutAdapter, tenantID, orderID, channel, operatorID string) (PayoutAttempt, error) {
	if adapter == nil || strings.TrimSpace(channel) == "" || strings.TrimSpace(operatorID) == "" {
		return PayoutAttempt{}, errors.New("withdraw: payout adapter, channel and operator_id are required")
	}
	order, attempt, err := s.claimPayout(ctx, tenantID, orderID, channel)
	if err != nil {
		return attempt, err
	}
	if attempt.Status == PayoutSucceeded || attempt.Status == PayoutFailed {
		return attempt, nil
	}
	if err := s.capturePayout(ctx, lg, orderID, order, operatorID); err != nil {
		return attempt, err
	}

	request := payoutRequest(orderID, channel, order)
	var result PayoutResult
	if attempt.Reference != "" {
		result, err = adapter.Query(ctx, request)
	} else {
		result, err = adapter.Submit(ctx, request)
	}
	if err != nil {
		result = PayoutResult{Status: PayoutUnknown, ErrorCode: err.Error()}
	}
	if err := validatePayoutResult(result); err != nil {
		return attempt, err
	}
	attempt, err = s.recordPayoutResult(ctx, tenantID, orderID, result)
	if err != nil {
		return attempt, err
	}
	if result.Status == PayoutUnknown {
		return attempt, fmt.Errorf("withdraw: payout result unknown: %s", result.ErrorCode)
	}
	return attempt, nil
}

func (s *Store) claimPayout(ctx context.Context, tenantID, orderID, channel string) (payoutOrder, PayoutAttempt, error) {
	var order payoutOrder
	var attempt PayoutAttempt
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return order, attempt, fmt.Errorf("withdraw: begin payout claim: %w", err)
	}
	defer tx.Rollback(ctx)

	order.tenantID = tenantID
	var payoutChannel, payoutRef *string
	err = tx.QueryRow(ctx, `
		SELECT user_id, payee_id, currency, amount_minor, fee_minor, status, payout_channel, payout_ref
		FROM withdrawal_orders WHERE id = $1 AND tenant_id = $2 FOR UPDATE`,
		orderID, tenantID).Scan(&order.userID, &order.payeeID, &order.currency, &order.amount, &order.fee,
		&order.status, &payoutChannel, &payoutRef)
	if errors.Is(err, pgx.ErrNoRows) {
		return order, attempt, errors.New("withdraw: order not found")
	}
	if err != nil {
		return order, attempt, fmt.Errorf("withdraw: load payout order: %w", err)
	}
	if payoutChannel != nil {
		order.channel = *payoutChannel
	}
	if payoutRef != nil {
		order.payoutRef = *payoutRef
	}
	if order.status == 5 {
		attempt, err = scanPayoutAttempt(tx.QueryRow(ctx, payoutAttemptQuery+` AND withdrawal_id = $1`, orderID))
		return order, attempt, err
	}
	if order.status != 3 && order.status != 4 {
		return order, attempt, fmt.Errorf("withdraw: order cannot start payout from status %d", order.status)
	}
	if order.channel != "" && order.channel != channel {
		return order, attempt, errors.New("withdraw: payout channel cannot change on retry")
	}
	if order.status == 3 {
		requestBody, err := json.Marshal(payoutRequest(orderID, channel, order))
		if err != nil {
			return order, attempt, fmt.Errorf("withdraw: encode payout request: %w", err)
		}
		attempt, err = scanPayoutAttempt(tx.QueryRow(ctx, `
			INSERT INTO payout_attempts (withdrawal_id, channel, attempt_no, status, request_body)
			VALUES ($1, $2, 1, $3, $4) RETURNING id, withdrawal_id, channel, attempt_no, status,
				COALESCE(channel_ref, ''), COALESCE(error_code, ''), created_at, updated_at`,
			orderID, channel, PayoutPending, requestBody))
		if err != nil {
			return order, attempt, fmt.Errorf("withdraw: claim payout attempt: %w", err)
		}
		tag, err := tx.Exec(ctx, `
			UPDATE withdrawal_orders SET status = 4, payout_channel = $3
			WHERE id = $1 AND tenant_id = $2 AND status = 3`, orderID, tenantID, channel)
		if err != nil {
			return order, attempt, fmt.Errorf("withdraw: mark paying: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return order, attempt, errors.New("withdraw: order left approved state concurrently")
		}
		order.status = 4
		order.channel = channel
	} else {
		attempt, err = scanPayoutAttempt(tx.QueryRow(ctx, payoutAttemptQuery+` AND withdrawal_id = $1`, orderID))
		if err != nil {
			return order, attempt, err
		}
		if attempt.Status == PayoutFailed {
			return order, attempt, errors.New("withdraw: payout already failed; refund the order")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return order, attempt, fmt.Errorf("withdraw: commit payout claim: %w", err)
	}
	return order, attempt, nil
}

const payoutAttemptQuery = `
	SELECT id, withdrawal_id, channel, attempt_no, status,
	       COALESCE(channel_ref, ''), COALESCE(error_code, ''), created_at, updated_at
	FROM payout_attempts WHERE withdrawal_id = $1`

type payoutAttemptRow interface {
	Scan(dest ...any) error
}

func scanPayoutAttempt(row payoutAttemptRow) (PayoutAttempt, error) {
	var attempt PayoutAttempt
	err := row.Scan(&attempt.ID, &attempt.WithdrawalID, &attempt.Channel, &attempt.AttemptNo, &attempt.Status,
		&attempt.Reference, &attempt.ErrorCode, &attempt.CreatedAt, &attempt.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return attempt, errors.New("withdraw: payout attempt not found")
	}
	if err != nil {
		return attempt, fmt.Errorf("withdraw: scan payout attempt: %w", err)
	}
	return attempt, nil
}

func (s *Store) capturePayout(ctx context.Context, lg *ledger.Store, orderID string, order payoutOrder, operatorID string) error {
	walletID, err := lg.CreateAccount(ctx, order.tenantID, order.userID, order.currency)
	if err != nil {
		return fmt.Errorf("withdraw: ensure payout wallet: %w", err)
	}
	transitID, err := lg.EnsurePlatformAccount(ctx, order.tenantID, "CHANNEL_IN_TRANSIT", order.currency)
	if err != nil {
		return fmt.Errorf("withdraw: ensure transit account: %w", err)
	}
	_, err = lg.Post(ctx, ledger.PostParams{
		TenantID: order.tenantID, JournalNo: "withdraw-capture:" + orderID,
		BizType: "withdraw", BizRef: orderID, Currency: order.currency,
		OperatorType: 3, OperatorID: operatorID,
		Entries: []ledger.Entry{
			{AccountID: walletID, Bucket: 2, Direction: "D", Amount: order.amount},
			{AccountID: transitID, Bucket: 1, Direction: "C", Amount: order.amount},
		},
	})
	if err != nil {
		return fmt.Errorf("withdraw: capture: %w", err)
	}
	return nil
}

func validatePayoutResult(result PayoutResult) error {
	if result.Status < PayoutPending || result.Status > PayoutUnknown {
		return fmt.Errorf("withdraw: invalid payout result status %d", result.Status)
	}
	if result.Status == PayoutSucceeded && strings.TrimSpace(result.Reference) == "" {
		return errors.New("withdraw: successful payout requires a channel reference")
	}
	return nil
}

func (s *Store) recordPayoutResult(ctx context.Context, tenantID, orderID string, result PayoutResult) (PayoutAttempt, error) {
	var attempt PayoutAttempt
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return attempt, fmt.Errorf("withdraw: begin payout result: %w", err)
	}
	defer tx.Rollback(ctx)
	var status int16
	if err := tx.QueryRow(ctx, `SELECT status FROM withdrawal_orders WHERE id = $1 AND tenant_id = $2 FOR UPDATE`, orderID, tenantID).Scan(&status); err != nil {
		return attempt, fmt.Errorf("withdraw: lock payout result: %w", err)
	}
	if status == 7 || status == 5 {
		return scanPayoutAttempt(tx.QueryRow(ctx, payoutAttemptQuery+` AND withdrawal_id = $1`, orderID))
	}
	if status != 4 {
		return attempt, fmt.Errorf("withdraw: order is not paying (status %d)", status)
	}
	responseBody, err := json.Marshal(result)
	if err != nil {
		return attempt, fmt.Errorf("withdraw: encode payout result: %w", err)
	}
	tag, err := tx.Exec(ctx, `
		UPDATE payout_attempts SET status = $2, channel_ref = $3, error_code = $4,
			response_body = $5, updated_at = now()
		WHERE withdrawal_id = $1 AND status IN (1, 4)`,
		orderID, result.Status, nullablePayoutText(result.Reference), nullablePayoutText(result.ErrorCode), responseBody)
	if err != nil {
		return attempt, fmt.Errorf("withdraw: record payout result: %w", err)
	}
	attempt, err = scanPayoutAttempt(tx.QueryRow(ctx, payoutAttemptQuery+` AND withdrawal_id = $1`, orderID))
	if err != nil {
		return attempt, err
	}
	if tag.RowsAffected() == 0 && attempt.Status != result.Status {
		return attempt, nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE withdrawal_orders SET payout_ref = COALESCE($3, payout_ref)
		WHERE id = $1 AND tenant_id = $2 AND status = 4`, orderID, tenantID, nullablePayoutText(attempt.Reference)); err != nil {
		return attempt, fmt.Errorf("withdraw: record payout reference: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return attempt, fmt.Errorf("withdraw: commit payout result: %w", err)
	}
	return attempt, nil
}

// ListPayoutPending returns the oldest paying orders with a configured channel
// for one tenant. Non-positive limits default to 100 and limits above 500 are
// capped so a scheduler cannot request an unbounded scan.
func (s *Store) ListPayoutPending(ctx context.Context, tenantID string, limit int) ([]PayoutPendingOrder, error) {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return nil, errors.New("withdraw: tenant_id is required")
	}
	if limit <= 0 {
		limit = 100
	} else if limit > 500 {
		limit = 500
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, tenant_id, payout_channel, currency, amount_minor, fee_minor,
		       COALESCE(payout_ref, ''), created_at
		FROM withdrawal_orders
		WHERE tenant_id = $1 AND status = 4
		  AND payout_channel IS NOT NULL AND btrim(payout_channel) <> ''
		ORDER BY created_at, id
		LIMIT $2`, tenantID, limit)
	if err != nil {
		return nil, fmt.Errorf("withdraw: list payout pending: %w", err)
	}
	defer rows.Close()

	items := make([]PayoutPendingOrder, 0)
	for rows.Next() {
		var item PayoutPendingOrder
		if err := rows.Scan(&item.ID, &item.TenantID, &item.Channel, &item.Currency,
			&item.AmountMinor, &item.FeeMinor, &item.PayoutRef, &item.CreatedAt); err != nil {
			return nil, fmt.Errorf("withdraw: scan payout pending: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("withdraw: iterate payout pending: %w", err)
	}
	return items, nil
}

func nullablePayoutText(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func (s *Store) ConfirmPayout(ctx context.Context, lg *ledger.Store, adapter PayoutAdapter, tenantID, orderID, operatorID string) (PayoutAttempt, error) {
	if adapter == nil {
		return PayoutAttempt{}, errors.New("withdraw: payout adapter is required")
	}
	order, attempt, err := s.loadPayoutForConfirmation(ctx, tenantID, orderID)
	if err != nil {
		return PayoutAttempt{}, err
	}
	if order.status == 5 {
		return attempt, nil
	}
	if order.status != 4 {
		return attempt, fmt.Errorf("withdraw: order cannot be confirmed from status %d", order.status)
	}
	if attempt.Status == PayoutFailed {
		return attempt, errors.New("withdraw: payout failed; refund the order")
	}

	if attempt.Status != PayoutSucceeded {
		result, queryErr := adapter.Query(ctx, payoutRequest(orderID, order.channel, order))
		if queryErr != nil {
			result = PayoutResult{Status: PayoutUnknown, ErrorCode: queryErr.Error()}
		}
		if err := validatePayoutResult(result); err != nil {
			return attempt, err
		}
		attempt, err = s.recordPayoutResult(ctx, tenantID, orderID, result)
		if err != nil {
			return attempt, err
		}
		if attempt.Status == PayoutUnknown || attempt.Status == PayoutPending {
			return attempt, nil
		}
		if attempt.Status == PayoutFailed {
			if err := s.FailWithdrawal(ctx, lg, tenantID, orderID, "WDR_PAYOUT_FAILED", attempt.ErrorCode); err != nil {
				return attempt, err
			}
			return attempt, nil
		}
	}

	if err := s.settlePayout(ctx, lg, orderID, order, operatorID); err != nil {
		return attempt, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return attempt, fmt.Errorf("withdraw: begin confirmation: %w", err)
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE withdrawal_orders SET status = 5, payout_ref = $3, paid_at = now()
		WHERE id = $1 AND tenant_id = $2 AND status = 4`, orderID, tenantID, attempt.Reference)
	if err != nil {
		return attempt, fmt.Errorf("withdraw: mark paid: %w", err)
	}
	if tag.RowsAffected() == 0 {
		var status int16
		if err := tx.QueryRow(ctx, `SELECT status FROM withdrawal_orders WHERE id = $1 AND tenant_id = $2`, orderID, tenantID).Scan(&status); err != nil {
			return attempt, fmt.Errorf("withdraw: reload confirmation: %w", err)
		}
		if status == 5 {
			return attempt, tx.Commit(ctx)
		}
		return attempt, errors.New("withdraw: order left paying state concurrently")
	}
	if _, err := tx.Exec(ctx, `UPDATE payout_attempts SET status = $2, channel_ref = $3, updated_at = now() WHERE withdrawal_id = $1`,
		orderID, PayoutSucceeded, attempt.Reference); err != nil {
		return attempt, fmt.Errorf("withdraw: confirm payout attempt: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return attempt, fmt.Errorf("withdraw: commit confirmation: %w", err)
	}
	return attempt, nil
}

func (s *Store) loadPayoutForConfirmation(ctx context.Context, tenantID, orderID string) (payoutOrder, PayoutAttempt, error) {
	var order payoutOrder
	order.tenantID = tenantID
	var channel, ref *string
	err := s.pool.QueryRow(ctx, `
		SELECT user_id, payee_id, currency, amount_minor, fee_minor, status, payout_channel, payout_ref
		FROM withdrawal_orders WHERE id = $1 AND tenant_id = $2`, orderID, tenantID).
		Scan(&order.userID, &order.payeeID, &order.currency, &order.amount, &order.fee, &order.status, &channel, &ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return order, PayoutAttempt{}, errors.New("withdraw: order not found")
	}
	if err != nil {
		return order, PayoutAttempt{}, fmt.Errorf("withdraw: load confirmation order: %w", err)
	}
	if channel != nil {
		order.channel = *channel
	}
	if ref != nil {
		order.payoutRef = *ref
	}
	attempt, err := scanPayoutAttempt(s.pool.QueryRow(ctx, payoutAttemptQuery+` AND withdrawal_id = $1`, orderID))
	return order, attempt, err
}

func (s *Store) settlePayout(ctx context.Context, lg *ledger.Store, orderID string, order payoutOrder, operatorID string) error {
	transitID, err := lg.EnsurePlatformAccount(ctx, order.tenantID, "CHANNEL_IN_TRANSIT", order.currency)
	if err != nil {
		return fmt.Errorf("withdraw: ensure transit account: %w", err)
	}
	settlementID, err := lg.EnsurePlatformAccount(ctx, order.tenantID, "BANK_SETTLEMENT", order.currency)
	if err != nil {
		return fmt.Errorf("withdraw: ensure settlement account: %w", err)
	}
	entries := []ledger.Entry{
		{AccountID: settlementID, Bucket: 1, Direction: "D", Amount: order.amount},
		{AccountID: transitID, Bucket: 1, Direction: "C", Amount: order.amount - order.fee},
	}
	if order.fee > 0 {
		revenueID, err := lg.EnsurePlatformAccount(ctx, order.tenantID, "PLATFORM_REVENUE", order.currency)
		if err != nil {
			return fmt.Errorf("withdraw: ensure revenue account: %w", err)
		}
		entries = append(entries, ledger.Entry{AccountID: revenueID, Bucket: 1, Direction: "C", Amount: order.fee})
	}
	_, err = lg.Post(ctx, ledger.PostParams{
		TenantID: order.tenantID, JournalNo: "withdraw-settle:" + orderID,
		BizType: "withdraw", BizRef: orderID, Currency: order.currency,
		OperatorType: 3, OperatorID: operatorID,
		Entries: entries,
	})
	if err != nil {
		return fmt.Errorf("withdraw: settle: %w", err)
	}
	return nil
}
