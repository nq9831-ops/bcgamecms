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
func (s *Store) CreateChainDepositOrder(ctx context.Context, tenantID, userID, channelID, currency string, amountMinor int64, idempotencyKey string) (string, string, error) {
	if err := validateDepositAmount(amountMinor); err != nil {
		return "", "", err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", "", fmt.Errorf("deposit: begin chain order: %w", err)
	}
	defer tx.Rollback(ctx)

	orderID, created, err := s.createDepositOrderTx(ctx, tx, tenantID, userID, channelID, currency, amountMinor, idempotencyKey, true)
	if err != nil {
		return "", "", err
	}
	var address string
	if created {
		address, err = allocateFreeAddress(ctx, tx, tenantID, ChainTRC20, orderID)
	} else {
		address, err = boundAddress(ctx, tx, tenantID, ChainTRC20, orderID)
	}
	if err != nil {
		return "", "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", "", fmt.Errorf("deposit: commit chain order: %w", err)
	}
	return orderID, address, nil
}
