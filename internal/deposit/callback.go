package deposit

import (
	"context"
	"errors"
	"fmt"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
)

// ProcessCallback handles a payment callback and credits the user wallet.
//
// Callback processing is re-entrant: a redelivery of the same callback after a
// failed ledger post resumes the credit instead of being swallowed by the
// idempotency claim (DEP-023: 账本失败 → 回调返回失败，通道重试). The credit
// itself is idempotent because the journal number is derived from the order id.
//
// Order status handling (12 号 DEP-015/021/023):
//   - 1 (待支付) / 2 (支付中) → 3 (已支付), then credit → 4 (已入账)
//   - 3 (已支付) → retry the credit; ledger failure leaves it retryable
//   - 4 (已入账) → duplicate callback, no-op and return success
//   - 1/2/3 with mismatched amount, or 5/6 (失败/关闭) → 7 (挂账), manual review
//
// Every abnormal branch also appends a deduplicated row to deposit_diffs
// (14 号 REC-020/021/024) so operations can close the discrepancy manually.
func (s *Store) ProcessCallback(ctx context.Context, lg *ledger.Store, tenantID, channelID, channelOrderID, orderID, eventType string, amountMinor int64) error {
	if eventType != "paid" {
		// failed/refunded are out of the M1 slice.
		return nil
	}

	// Claim the callback idempotently. A duplicate claim must NOT end the flow:
	// the previous attempt may have stopped before the ledger post committed.
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO payment_callbacks (tenant_id, channel_id, channel_order_id, order_id, event_type, verify_status, process_status)
		VALUES ($1, $2, $3, $4, $5, 1, 1)
		ON CONFLICT (channel_id, channel_order_id, event_type) WHERE channel_order_id IS NOT NULL DO NOTHING`,
		tenantID, channelID, channelOrderID, orderID, eventType); err != nil {
		return fmt.Errorf("deposit: callback claim: %w", err)
	}

	var (
		userID   string
		amount   int64
		fee      int64
		currency string
		status   int16
	)
	err := s.pool.QueryRow(ctx, `
		SELECT user_id, amount_minor, fee_minor, currency, status
		FROM deposit_orders WHERE id = $1 AND tenant_id = $2`,
		orderID, tenantID).Scan(&userID, &amount, &fee, &currency, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		// REC-021: 平台无单的长款也落差异池，资金凭证不丢弃.
		// Use the channel currency so reconciliation can safely deduplicate this
		// orderless diff through the channel unique index.
		var currency *string
		if err := s.pool.QueryRow(ctx, `
			SELECT currency FROM payment_channels WHERE id = $1 AND tenant_id = $2`,
			channelID, tenantID).Scan(&currency); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("deposit: order not found, load channel currency: %w", err)
		}
		if _, err := s.recordOverpayment(ctx, Overpayment{
			TenantID:       tenantID,
			ChannelID:      channelID,
			ChannelOrderID: channelOrderID,
			AmountMinor:    amountMinor,
		}, currency); err != nil {
			return fmt.Errorf("deposit: order not found, record diff: %w", err)
		}
		return errors.New("deposit: order not found")
	}
	if err != nil {
		return fmt.Errorf("deposit: load order: %w", err)
	}

	if amountMinor != amount {
		// DEP-021: 金额不符整单挂账，差额不入账.
		s.parkOrder(ctx, tenantID, orderID)
		s.markCallback(ctx, channelID, channelOrderID, eventType, 2, 2)
		if err := s.recordDiff(ctx, diffInsert{
			TenantID:       tenantID,
			Type:           DiffTypeAmountMismatch,
			OrderID:        &orderID,
			UserID:         &userID,
			ChannelID:      &channelID,
			ChannelOrderID: &channelOrderID,
			PlatformMinor:  &amount,
			ChannelMinor:   &amountMinor,
			Currency:       &currency,
		}); err != nil {
			return fmt.Errorf("deposit: amount mismatch, record diff: %w", err)
		}
		return errors.New("deposit: amount mismatch")
	}

	switch status {
	case 4:
		// 已入账订单收到重复回调必须返回成功 (12 §回调), and must not credit again.
		// Credit hooks ran before the 3→4 flip, so they are already delivered.
		s.markCallback(ctx, channelID, channelOrderID, eventType, 1, 3)
		return nil

	case 1, 2:
		tag, err := s.pool.Exec(ctx, `
			UPDATE deposit_orders SET status = 3, paid_at = now(), channel_order_id = $3
			WHERE id = $1 AND tenant_id = $2 AND status IN (1, 2)`,
			orderID, tenantID, channelOrderID)
		if err != nil {
			return fmt.Errorf("deposit: mark paid: %w", err)
		}
		if tag.RowsAffected() == 0 {
			// A concurrent callback won the transition; credit if it reached 3.
			if err := s.pool.QueryRow(ctx,
				`SELECT status FROM deposit_orders WHERE id = $1 AND tenant_id = $2`,
				orderID, tenantID).Scan(&status); err != nil {
				return fmt.Errorf("deposit: re-read order: %w", err)
			}
			if status != 3 {
				s.markCallback(ctx, channelID, channelOrderID, eventType, 1, 3)
				return nil
			}
		}

	case 3:
		// Left paid-but-uncredited by an earlier attempt: retry the credit.

	case 5, 6:
		// DEP-015: 关单后回调 → 挂账人工处理, 不丢弃资金凭证.
		if _, err := s.pool.Exec(ctx, `
			UPDATE deposit_orders SET status = 7
			WHERE id = $1 AND tenant_id = $2 AND status IN (5, 6)`,
			orderID, tenantID); err != nil {
			return fmt.Errorf("deposit: park closed order: %w", err)
		}
		s.markCallback(ctx, channelID, channelOrderID, eventType, 1, 2)
		if err := s.recordDiff(ctx, diffInsert{
			TenantID:       tenantID,
			Type:           DiffTypeStatusMismatch,
			OrderID:        &orderID,
			UserID:         &userID,
			ChannelID:      &channelID,
			ChannelOrderID: &channelOrderID,
			PlatformMinor:  &amount,
			ChannelMinor:   &amountMinor,
			Currency:       &currency,
		}); err != nil {
			return fmt.Errorf("deposit: callback on closed/failed order parked for review, record diff: %w", err)
		}
		return errors.New("deposit: callback on closed/failed order parked for review")

	default: // 7 挂账及以上
		return fmt.Errorf("deposit: order in status %d, manual handling required", status)
	}

	// status is 3 from here on: (re)post to the ledger. Post is idempotent on
	// the journal number, so redelivery after a partial failure credits once.
	if err := s.creditOrder(ctx, lg, tenantID, orderID, userID, currency, amount-fee); err != nil {
		return err // order stays at 3 → retryable
	}
	return nil
}

// RetryUncredited re-drives orders stuck at status=3 (已支付未入账) by
// re-posting their credit journals. It is the sweeper counterpart to channel
// redelivery for when the channel never retries (DEP-020/023).
func (s *Store) RetryUncredited(ctx context.Context, lg *ledger.Store, limit int) (scanned, credited int, lastErr error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, tenant_id, user_id, amount_minor, fee_minor, currency
		FROM deposit_orders WHERE status = 3
		ORDER BY paid_at LIMIT $1`, limit)
	if err != nil {
		return 0, 0, fmt.Errorf("deposit: scan uncredited: %w", err)
	}
	type pendingCredit struct {
		orderID, tenantID, userID, currency string
		credit                              int64
	}
	var pending []pendingCredit
	for rows.Next() {
		var p pendingCredit
		var amount, fee int64
		if err := rows.Scan(&p.orderID, &p.tenantID, &p.userID, &amount, &fee, &p.currency); err != nil {
			rows.Close()
			return 0, 0, fmt.Errorf("deposit: scan row: %w", err)
		}
		p.credit = amount - fee
		pending = append(pending, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, fmt.Errorf("deposit: iterate rows: %w", err)
	}

	for _, p := range pending {
		scanned++
		if err := s.creditOrder(ctx, lg, p.tenantID, p.orderID, p.userID, p.currency, p.credit); err != nil {
			lastErr = err
			continue
		}
		credited++
	}
	return scanned, credited, lastErr
}

// creditOrder posts the wallet credit for an order in status 3 and moves it to
// 4. The journal number is the order id, so a retry after an ambiguous error
// resolves to the original journal instead of double-crediting.
func (s *Store) creditOrder(ctx context.Context, lg *ledger.Store, tenantID, orderID, userID, currency string, credit int64) error {
	walletID, err := lg.CreateAccount(ctx, tenantID, userID, currency)
	if err != nil {
		return fmt.Errorf("deposit: ensure wallet: %w", err)
	}
	transitID, err := lg.EnsurePlatformAccount(ctx, tenantID, "CHANNEL_IN_TRANSIT", currency)
	if err != nil {
		return fmt.Errorf("deposit: ensure transit account: %w", err)
	}
	if _, err := lg.Post(ctx, ledger.PostParams{
		TenantID:     tenantID,
		JournalNo:    "deposit:" + orderID,
		BizType:      "deposit",
		BizRef:       orderID,
		Currency:     currency,
		OperatorType: 1,
		OperatorID:   "system",
		Entries: []ledger.Entry{
			{AccountID: transitID, Bucket: 1, Direction: "D", Amount: credit},
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: credit},
		},
	}); err != nil {
		return fmt.Errorf("deposit: ledger post: %w", err)
	}

	// Hooks run before the 3→4 flip: a failure leaves the order retryable
	// (callback redelivery or the uncredited sweeper re-drives both steps).
	if err := s.notifyCredited(ctx, tenantID, userID, currency, orderID, credit); err != nil {
		return err
	}

	tag, err := s.pool.Exec(ctx, `
		UPDATE deposit_orders SET status = 4, credited_minor = $3, credited_at = now()
		WHERE id = $1 AND tenant_id = $2 AND status = 3`,
		orderID, tenantID, credit)
	if err != nil {
		return fmt.Errorf("deposit: mark credited: %w", err)
	}
	if tag.RowsAffected() == 0 {
		// Lost the 3→4 race to a concurrent retry; consistent iff it won.
		var status int16
		if err := s.pool.QueryRow(ctx,
			`SELECT status FROM deposit_orders WHERE id = $1 AND tenant_id = $2`,
			orderID, tenantID).Scan(&status); err != nil {
			return fmt.Errorf("deposit: re-read order: %w", err)
		}
		if status != 4 {
			return fmt.Errorf("deposit: mark credited raced, order status %d", status)
		}
	}
	return nil
}

// parkOrder moves a still-uncredited order to status 7 (挂账) for manual
// handling. Credited orders are never parked.
func (s *Store) parkOrder(ctx context.Context, tenantID, orderID string) {
	_, _ = s.pool.Exec(ctx, `
		UPDATE deposit_orders SET status = 7
		WHERE id = $1 AND tenant_id = $2 AND status IN (1, 2, 3)`,
		orderID, tenantID)
}

// markCallback records the processing outcome on the callback row.
func (s *Store) markCallback(ctx context.Context, channelID, channelOrderID, eventType string, verifyStatus, processStatus int16) {
	_, _ = s.pool.Exec(ctx, `
		UPDATE payment_callbacks SET verify_status = $4, process_status = $5
		WHERE channel_id = $1 AND channel_order_id = $2 AND event_type = $3`,
		channelID, channelOrderID, eventType, verifyStatus, processStatus)
}
