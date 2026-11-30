package deposit

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ChainTRC20 is the only supported collection chain in this phase. ERC20 needs
// its own scanner and address pool dimension before it can be added here.
const ChainTRC20 = "trc20"

// CreateChainDepositOrder creates a deposit order on an on-chain collection
// channel and binds a pool address to it. The ordinary CreateDepositOrder path
// is untouched, so fiat channels keep their exact existing behavior.
//
// Replaying the same idempotency key returns the original order and its original
// address. When the pool is exhausted the order is closed instead of being left
// pending without a collection address, and the caller gets ErrNoAddress.
func (s *Store) CreateChainDepositOrder(ctx context.Context, tenantID, userID, channelID, currency string, amountMinor int64, idempotencyKey string) (string, string, error) {
	var channelType string
	err := s.pool.QueryRow(ctx, `
		SELECT type FROM payment_channels WHERE id = $1 AND tenant_id = $2`,
		channelID, tenantID).Scan(&channelType)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", fmt.Errorf("deposit: channel %q not found", channelID)
	}
	if err != nil {
		return "", "", fmt.Errorf("deposit: check channel type: %w", err)
	}
	if channelType != "crypto" {
		return "", "", errors.New("deposit: chain deposit requires a crypto channel")
	}

	orderID, err := s.CreateDepositOrder(ctx, tenantID, userID, channelID, currency, amountMinor, idempotencyKey)
	if err != nil {
		return "", "", err
	}

	address, err := s.AllocateAddress(ctx, tenantID, ChainTRC20, orderID)
	if errors.Is(err, ErrNoAddress) {
		// Conditional close: an order that already advanced past 待支付 (a replay
		// of a paid order) must never be rolled back by a pool shortage.
		if _, closeErr := s.pool.Exec(ctx, `
			UPDATE deposit_orders SET status = 6
			WHERE id = $1 AND tenant_id = $2 AND status = 1`, orderID, tenantID); closeErr != nil {
			return "", "", fmt.Errorf("deposit: close address-less order: %w", closeErr)
		}
		return "", "", ErrNoAddress
	}
	if err != nil {
		return "", "", err
	}
	return orderID, address, nil
}
