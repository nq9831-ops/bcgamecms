package deposit

import (
	"context"
	"errors"
	"fmt"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
)

// ErrCallbackOrderNotFound indicates that the callback order does not exist.
var ErrCallbackOrderNotFound = errors.New("deposit: order not found")

// ErrCallbackAmountMismatch indicates that the callback amount differs from the order.
var ErrCallbackAmountMismatch = errors.New("deposit: amount mismatch")

type callbackDomainError struct {
	message  string
	sentinel error
	cause    error
}

func (e *callbackDomainError) Error() string {
	return e.message
}

func (e *callbackDomainError) Unwrap() []error {
	return []error{e.sentinel, e.cause}
}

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
	// Classify by the stored order, not the caller's channel ID. Otherwise a
	// mismatched channel on an inbound callback could bypass the receipt gate.
	chain, err := isTRC20Order(ctx, s.pool, orderID, tenantID, channelID)
	if err != nil {
		return fmt.Errorf("deposit: classify callback order: %w", err)
	}
	if chain {
		return s.processTRC20Callback(ctx, lg, tenantID, channelID, channelOrderID, orderID, eventType, amountMinor)
	}
	if err := s.claimCallback(ctx, tenantID, channelID, channelOrderID, orderID, eventType); err != nil {
		return err
	}

	var (
		userID   string
		amount   int64
		fee      int64
		currency string
		status   int16
	)
	err = s.pool.QueryRow(ctx, `
		SELECT user_id, amount_minor, fee_minor, currency, status
		FROM deposit_orders WHERE id = $1 AND tenant_id = $2`,
		orderID, tenantID).Scan(&userID, &amount, &fee, &currency, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		if eventType != "paid" {
			s.markCallback(ctx, channelID, channelOrderID, eventType, 1, 4)
			return errors.New("deposit: non-paid callback order not found")
		}
		// REC-021: 平台无单的长款也落差异池，资金凭证不丢弃.
		// Use the channel currency so reconciliation can safely deduplicate this
		// orderless diff through the channel unique index.
		var currency *string
		if err := s.pool.QueryRow(ctx, `
			SELECT currency FROM payment_channels WHERE id = $1 AND tenant_id = $2`,
			channelID, tenantID).Scan(&currency); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return &callbackDomainError{
				message:  fmt.Sprintf("deposit: order not found, load channel currency: %v", err),
				sentinel: ErrCallbackOrderNotFound,
				cause:    err,
			}
		}
		if _, err := s.recordOverpayment(ctx, Overpayment{
			TenantID:       tenantID,
			ChannelID:      channelID,
			ChannelOrderID: channelOrderID,
			AmountMinor:    amountMinor,
		}, currency); err != nil {
			return &callbackDomainError{
				message:  fmt.Sprintf("deposit: order not found, record diff: %v", err),
				sentinel: ErrCallbackOrderNotFound,
				cause:    err,
			}
		}
		return ErrCallbackOrderNotFound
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
			return &callbackDomainError{
				message:  fmt.Sprintf("deposit: amount mismatch, record diff: %v", err),
				sentinel: ErrCallbackAmountMismatch,
				cause:    err,
			}
		}
		return ErrCallbackAmountMismatch
	}

	if eventType == "refunded" {
		return s.refundOrder(ctx, lg, tenantID, channelID, channelOrderID, orderID, userID, currency, amount, status)
	}
	if eventType == "failed" {
		return s.failOrder(ctx, tenantID, channelID, channelOrderID, orderID, userID, currency, amount, status)
	}
	if eventType != "paid" {
		s.markCallback(ctx, channelID, channelOrderID, eventType, 1, 4)
		return fmt.Errorf("deposit: unsupported callback event %q", eventType)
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

func (s *Store) failOrder(ctx context.Context, tenantID, channelID, channelOrderID, orderID, userID, currency string, amount int64, status int16) error {
	switch status {
	case 1, 2:
		if _, err := s.pool.Exec(ctx, `UPDATE deposit_orders SET status = 5 WHERE id=$1 AND tenant_id=$2 AND status IN (1,2)`, orderID, tenantID); err != nil {
			return fmt.Errorf("deposit: mark failed: %w", err)
		}
		s.markCallback(ctx, channelID, channelOrderID, "failed", 1, 3)
		return nil
	case 5, 6, 8:
		s.markCallback(ctx, channelID, channelOrderID, "failed", 1, 3)
		return nil
	default:
		return s.parkCallbackMismatch(ctx, "failed", tenantID, channelID, channelOrderID, orderID, userID, currency, amount, amount, status)
	}
}

func (s *Store) refundOrder(ctx context.Context, lg *ledger.Store, tenantID, channelID, channelOrderID, orderID, userID, currency string, amount int64, status int16) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("deposit: begin refund: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := tx.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id=$1 AND tenant_id=$2 FOR UPDATE`, orderID, tenantID).Scan(&status); err != nil {
		return fmt.Errorf("deposit: lock refund order: %w", err)
	}
	if status == 8 {
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("deposit: commit duplicate refund: %w", err)
		}
		s.markCallback(ctx, channelID, channelOrderID, "refunded", 1, 3)
		return nil
	}

	var credited int64
	if status == 1 || status == 2 || status == 3 {
		posted, err := lg.JournalExists(ctx, "deposit:"+orderID)
		if err != nil {
			return err
		}
		if !posted {
			if _, err := tx.Exec(ctx, `UPDATE deposit_orders SET status=8, refunded_minor=0, refunded_at=now() WHERE id=$1 AND tenant_id=$2`, orderID, tenantID); err != nil {
				return fmt.Errorf("deposit: mark uncredited refund: %w", err)
			}
			if err := tx.Commit(ctx); err != nil {
				return fmt.Errorf("deposit: commit uncredited refund: %w", err)
			}
			s.markCallback(ctx, channelID, channelOrderID, "refunded", 1, 3)
			return nil
		}
		if status == 3 {
			if err := tx.QueryRow(ctx, `
				SELECT COALESCE(credited_minor, amount_minor - fee_minor, $3)
				FROM deposit_orders WHERE id=$1 AND tenant_id=$2`, orderID, tenantID, amount).Scan(&credited); err != nil {
				return fmt.Errorf("deposit: load paid order credit: %w", err)
			}
		} else {
			credited = amount
		}
	} else if status == 4 {
		if err := tx.QueryRow(ctx, `SELECT COALESCE(credited_minor,$3) FROM deposit_orders WHERE id=$1 AND tenant_id=$2`, orderID, tenantID, amount).Scan(&credited); err != nil {
			return fmt.Errorf("deposit: load credited amount: %w", err)
		}
	} else {
		if err := tx.Rollback(ctx); err != nil {
			return fmt.Errorf("deposit: rollback refund mismatch: %w", err)
		}
		return s.parkCallbackMismatch(ctx, "refunded", tenantID, channelID, channelOrderID, orderID, userID, currency, amount, amount, status)
	}

	walletID, err := lg.CreateAccount(ctx, tenantID, userID, currency)
	if err != nil {
		return fmt.Errorf("deposit: ensure refund wallet: %w", err)
	}
	transitID, err := lg.EnsurePlatformAccount(ctx, tenantID, "CHANNEL_IN_TRANSIT", currency)
	if err != nil {
		return fmt.Errorf("deposit: ensure refund transit: %w", err)
	}
	if credited > 0 {
		available, _, _, _, err := lg.GetBalance(ctx, walletID)
		if err != nil {
			return fmt.Errorf("deposit: read refund balance: %w", err)
		}
		if available < credited {
			if err := tx.Rollback(ctx); err != nil {
				return fmt.Errorf("deposit: rollback unfunded refund: %w", err)
			}
			s.markCallback(ctx, channelID, channelOrderID, "refunded", 1, 2)
			return s.parkCallbackMismatch(ctx, "refunded", tenantID, channelID, channelOrderID, orderID, userID, currency, credited, amount, status)
		}
		if _, err := lg.Post(ctx, ledger.PostParams{
			TenantID: tenantID, JournalNo: "deposit-refund:" + orderID, BizType: "deposit_refund", BizRef: orderID,
			Currency: currency, OperatorType: 1, OperatorID: "system",
			Entries: []ledger.Entry{
				{AccountID: walletID, Bucket: 1, Direction: "D", Amount: credited},
				{AccountID: transitID, Bucket: 1, Direction: "C", Amount: credited},
			},
		}); err != nil {
			return fmt.Errorf("deposit: ledger refund: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE deposit_orders SET status=8, refunded_minor=$3, refunded_at=now() WHERE id=$1 AND tenant_id=$2`, orderID, tenantID, credited); err != nil {
		return fmt.Errorf("deposit: mark refunded: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("deposit: commit refund: %w", err)
	}
	s.markCallback(ctx, channelID, channelOrderID, "refunded", 1, 3)
	return nil
}

func (s *Store) parkCallbackMismatch(ctx context.Context, eventType, tenantID, channelID, channelOrderID, orderID, userID, currency string, platformMinor, channelMinor int64, status int16) error {
	if _, err := s.pool.Exec(ctx, `UPDATE deposit_orders SET status=7 WHERE id=$1 AND tenant_id=$2 AND status=$3`, orderID, tenantID, status); err != nil {
		return fmt.Errorf("deposit: park callback mismatch: %w", err)
	}
	s.markCallback(ctx, channelID, channelOrderID, eventType, 1, 2)
	if err := s.recordDiff(ctx, diffInsert{
		TenantID: tenantID, Type: DiffTypeStatusMismatch, OrderID: &orderID, UserID: &userID,
		ChannelID: &channelID, ChannelOrderID: &channelOrderID,
		PlatformMinor: &platformMinor, ChannelMinor: &channelMinor, Currency: &currency,
	}); err != nil {
		return fmt.Errorf("deposit: callback mismatch, record diff: %w", err)
	}
	return fmt.Errorf("deposit: callback mismatch on order status %d, manual handling required", status)
}

// RetryUncredited re-drives orders stuck at status=3 (已支付未入账) by
// re-posting their credit journals. It is the sweeper counterpart to channel
// redelivery for when the channel never retries (DEP-020/023).
func (s *Store) RetryUncredited(ctx context.Context, lg *ledger.Store, limit int) (scanned, credited int, lastErr error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, tenant_id, user_id, amount_minor, fee_minor, currency, channel_id
		FROM deposit_orders WHERE status = 3
		ORDER BY paid_at LIMIT $1`, limit)
	if err != nil {
		return 0, 0, fmt.Errorf("deposit: scan uncredited: %w", err)
	}
	type pendingCredit struct {
		orderID, tenantID, userID, currency, channelID string
		credit                                         int64
	}
	var pending []pendingCredit
	for rows.Next() {
		var p pendingCredit
		var amount, fee int64
		if err := rows.Scan(&p.orderID, &p.tenantID, &p.userID, &amount, &fee, &p.currency, &p.channelID); err != nil {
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
		chain, err := isTRC20Order(ctx, s.pool, p.orderID, p.tenantID, p.channelID)
		if err != nil {
			lastErr = fmt.Errorf("deposit: classify retry order: %w", err)
			continue
		}
		if chain {
			var received int64
			err = s.pool.QueryRow(ctx, `SELECT received_minor FROM trc20_deposit_receipts WHERE order_id=$1`, p.orderID).Scan(&received)
			if err != nil {
				err = fmt.Errorf("deposit: cannot retry TRC20 order %s without frozen receipt: %w", p.orderID, err)
			} else {
				err = s.ProcessCallback(ctx, lg, p.tenantID, p.channelID, trc20OrderKey(p.orderID), p.orderID, "paid", received)
			}
		} else {
			err = s.creditOrder(ctx, lg, p.tenantID, p.orderID, p.userID, p.currency, p.credit)
		}
		if err != nil {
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
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("deposit: begin credit: %w", err)
	}
	defer tx.Rollback(ctx)
	var status int16
	if err := tx.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id=$1 AND tenant_id=$2 FOR UPDATE`, orderID, tenantID).Scan(&status); err != nil {
		return fmt.Errorf("deposit: lock credit order: %w", err)
	}
	if status != 3 {
		return nil
	}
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

	tag, err := tx.Exec(ctx, `
		UPDATE deposit_orders SET status = 4, credited_minor = $3, credited_at = now()
		WHERE id = $1 AND tenant_id = $2 AND status = 3`,
		orderID, tenantID, credit)
	if err != nil {
		return fmt.Errorf("deposit: mark credited: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("deposit: mark credited raced, order status %d", status)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("deposit: commit credit: %w", err)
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

// Duplicate claims still continue to settlement: a prior attempt may not have
// posted its journal or finalized the order.
func (s *Store) claimCallback(ctx context.Context, tenantID, channelID, channelOrderID, orderID, eventType string) error {
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO payment_callbacks (tenant_id, channel_id, channel_order_id, order_id, event_type, verify_status, process_status)
		VALUES ($1, $2, $3, $4, $5, 1, 1)
		ON CONFLICT (channel_id, channel_order_id, event_type) WHERE channel_order_id IS NOT NULL DO NOTHING`,
		tenantID, channelID, channelOrderID, orderID, eventType); err != nil {
		return fmt.Errorf("deposit: callback claim: %w", err)
	}
	return nil
}

// markCallback records the processing outcome on the callback row.
func (s *Store) markCallback(ctx context.Context, channelID, channelOrderID, eventType string, verifyStatus, processStatus int16) {
	_, _ = s.pool.Exec(ctx, `
		UPDATE payment_callbacks SET verify_status = $4, process_status = $5
		WHERE channel_id = $1 AND channel_order_id = $2 AND event_type = $3`,
		channelID, channelOrderID, eventType, verifyStatus, processStatus)
}
