package deposit

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TRC20Adapter reports observed chain transfers, not authorization to credit.
// The sweep freezes its own snapshot under the order lock before calling
// ProcessCallback; an adapter query is only a read of the current chain facts.
type TRC20Adapter struct {
	pool  *pgxpool.Pool
	chain string
}

// NewTRC20Adapter builds an adapter over the deposit pool for one chain.
func NewTRC20Adapter(pool *pgxpool.Pool, chain string) *TRC20Adapter {
	return &TRC20Adapter{pool: pool, chain: chain}
}

func (a *TRC20Adapter) QueryOrder(ctx context.Context, channelID, orderID string) (QueryResult, error) {
	var tenantID, address string
	err := a.pool.QueryRow(ctx, `
		SELECT a.tenant_id, a.address FROM deposit_addresses a
		JOIN deposit_orders o ON o.id=a.order_id AND o.tenant_id=a.tenant_id
		WHERE o.id=$1 AND a.chain=$2 AND o.channel_id=$3 AND o.currency='USDT'`,
		orderID, a.chain, channelID).Scan(&tenantID, &address)
	if errors.Is(err, pgx.ErrNoRows) {
		return QueryResult{State: ChannelOrderNotFound}, nil
	}
	if err != nil {
		return QueryResult{}, fmt.Errorf("deposit: load bound address for %s: %w", orderID, err)
	}

	var total int64
	err = a.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(amount_minor), 0) FROM chain_transfers
		WHERE tenant_id=$1 AND chain=$2 AND address=$3 AND currency='USDT' AND confirmed`,
		tenantID, a.chain, address).Scan(&total)
	if err != nil {
		return QueryResult{}, fmt.Errorf("deposit: read chain transfers for %s: %w", orderID, err)
	}
	if total <= 0 {
		return QueryResult{State: ChannelOrderPending}, nil
	}
	return QueryResult{State: ChannelOrderPaid, ChannelOrderID: trc20OrderKey(orderID), PaidMinor: total}, nil
}
