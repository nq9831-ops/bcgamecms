package deposit

import (
	"context"
	"errors"
	"fmt"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
)

// ProcessCallback handles a payment callback and credits the user wallet.
// It enforces the deposit safety invariants: the callback amount must equal
// the order amount, and a repeated callback must not credit twice (idempotent
// on (channel_id, channel_order_id, event_type)).
//
// Ledger posting runs against the ledger store (public schema), which is a
// separate connection from the deposit store's schema.
func (s *Store) ProcessCallback(ctx context.Context, lg *ledger.Store, tenantID, channelID, channelOrderID, orderID, eventType string, amountMinor int64) error {
	if eventType != "paid" {
		// failed/refunded are out of the M1 slice.
		return nil
	}

	// Idempotency claim: a duplicate callback returns without re-crediting.
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO payment_callbacks (tenant_id, channel_id, channel_order_id, order_id, event_type, verify_status, process_status)
		VALUES ($1, $2, $3, $4, $5, 1, 1)
		ON CONFLICT (channel_id, channel_order_id, event_type) WHERE channel_order_id IS NOT NULL DO NOTHING`,
		tenantID, channelID, channelOrderID, orderID, eventType)
	if err != nil {
		return fmt.Errorf("deposit: callback claim: %w", err)
	}
	if tag.RowsAffected() == 0 {
		_, _ = s.pool.Exec(ctx, `
			UPDATE payment_callbacks SET process_status = 3
			WHERE channel_id = $1 AND channel_order_id = $2 AND event_type = $3`,
			channelID, channelOrderID, eventType)
		return nil // duplicate: do not credit again
	}

	// Load the order and validate the amount.
	var (
		userID   string
		amount   int64
		fee      int64
		currency string
	)
	err = s.pool.QueryRow(ctx, `
		SELECT user_id, amount_minor, fee_minor, currency
		FROM deposit_orders WHERE id = $1 AND tenant_id = $2`,
		orderID, tenantID).Scan(&userID, &amount, &fee, &currency)
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New("deposit: order not found")
	}
	if err != nil {
		return fmt.Errorf("deposit: load order: %w", err)
	}
	if amountMinor != amount {
		_, _ = s.pool.Exec(ctx, `
			UPDATE payment_callbacks SET process_status = 4, verify_status = 2
			WHERE channel_id = $1 AND channel_order_id = $2 AND event_type = $3`,
			channelID, channelOrderID, eventType)
		return errors.New("deposit: amount mismatch")
	}

	// Transition 1 (待支付) -> 3 (已支付); 0 rows means another callback won.
	tag, err = s.pool.Exec(ctx, `
		UPDATE deposit_orders SET status = 3, paid_at = now(), channel_order_id = $3
		WHERE id = $1 AND tenant_id = $2 AND status = 1`,
		orderID, tenantID, channelOrderID)
	if err != nil {
		return fmt.Errorf("deposit: mark paid: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil // already processed by a concurrent callback
	}

	// Credit the wallet in the ledger: debit CHANNEL_IN_TRANSIT, credit USER_WALLET.
	credit := amount - fee
	walletID, err := lg.CreateAccount(ctx, tenantID, userID, currency)
	if err != nil {
		return fmt.Errorf("deposit: ensure wallet: %w", err)
	}
	transitID, err := lg.EnsurePlatformAccount(ctx, tenantID, "CHANNEL_IN_TRANSIT", currency)
	if err != nil {
		return fmt.Errorf("deposit: ensure transit account: %w", err)
	}
	journalNo := "deposit:" + orderID
	if _, err := lg.Post(ctx, ledger.PostParams{
		TenantID:     tenantID,
		JournalNo:    journalNo,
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

	// Transition 3 -> 4 (已入账).
	if _, err := s.pool.Exec(ctx, `
		UPDATE deposit_orders SET status = 4, credited_minor = $3, credited_at = now()
		WHERE id = $1 AND tenant_id = $2 AND status = 3`,
		orderID, tenantID, credit); err != nil {
		return fmt.Errorf("deposit: mark credited: %w", err)
	}
	return nil
}
