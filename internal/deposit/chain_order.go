package deposit

import (
	"context"
	"fmt"
)

// ChainTRC20 is the only supported collection chain in this phase. ERC20 needs
// its own scanner and address pool dimension before it can be added here.
const ChainTRC20 = "trc20"

// CreateChainDepositOrder gates and creates a USDT order and binds its first
// address before committing. An exhausted pool returns ErrNoAddress without
// persisting an order or consuming the idempotency key.
//
// A matching replay returns the existing binding, if any. Legacy orders with
// no binding cannot acquire one through replay, even when the pool is refilled.
// The returned status is the order's current database status: newly created
// orders are always 待支付 (1), while a replay exposes the true state (e.g. an
// already settled 3/4 order) so callers never present stale payment fields.
func (s *Store) CreateChainDepositOrder(ctx context.Context, tenantID, userID, channelID, currency string, amountMinor int64, idempotencyKey string) (string, string, int16, error) {
	if err := validateDepositAmount(amountMinor); err != nil {
		return "", "", 0, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", "", 0, fmt.Errorf("deposit: begin chain order: %w", err)
	}
	defer tx.Rollback(ctx)

	orderID, created, err := s.createDepositOrderTx(ctx, tx, tenantID, userID, channelID, currency, amountMinor, idempotencyKey, true)
	if err != nil {
		return "", "", 0, err
	}
	var address string
	var status int16 = 1
	if created {
		address, err = allocateFreeAddress(ctx, tx, tenantID, ChainTRC20, orderID)
	} else {
		if err := tx.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id = $1 AND tenant_id = $2`,
			orderID, tenantID).Scan(&status); err != nil {
			return "", "", 0, fmt.Errorf("deposit: read chain order status: %w", err)
		}
		address, err = boundAddress(ctx, tx, tenantID, ChainTRC20, orderID)
	}
	if err != nil {
		return "", "", 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", "", 0, fmt.Errorf("deposit: commit chain order: %w", err)
	}
	return orderID, address, status, nil
}
