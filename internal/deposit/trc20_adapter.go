package deposit

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TRC20Adapter answers channel order queries from locally recorded chain facts.
// ScanChain writes chain_transfers; this adapter only reads them, so the existing
// SweepOpenDeposits → ProcessCallback path stays the single credit route and
// idempotency, mismatch parking and the diff pool are inherited unchanged.
//
// The reported channel order id is the earliest confirmed transaction, which
// becomes the callback idempotency key. PaidMinor is the total confirmed amount
// received by the bound address, so a second payment surfaces as an overpayment
// diff instead of being silently ignored.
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
		SELECT tenant_id, address FROM deposit_addresses WHERE order_id = $1 AND chain = $2`,
		orderID, a.chain).Scan(&tenantID, &address)
	if errors.Is(err, pgx.ErrNoRows) {
		return QueryResult{State: ChannelOrderNotFound}, nil
	}
	if err != nil {
		return QueryResult{}, fmt.Errorf("deposit: load bound address for %s: %w", orderID, err)
	}

	var total int64
	var txid string
	err = a.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(amount_minor), 0),
			COALESCE((
				SELECT t2.txid FROM chain_transfers t2
				WHERE t2.tenant_id = $1 AND t2.chain = $2 AND t2.address = $3 AND t2.confirmed
				ORDER BY t2.block_number, t2.log_index LIMIT 1), '')
		FROM chain_transfers t1
		WHERE t1.tenant_id = $1 AND t1.chain = $2 AND t1.address = $3 AND t1.confirmed`,
		tenantID, a.chain, address).Scan(&total, &txid)
	if err != nil {
		return QueryResult{}, fmt.Errorf("deposit: read chain transfers for %s: %w", orderID, err)
	}
	if total <= 0 {
		return QueryResult{State: ChannelOrderPending}, nil
	}
	return QueryResult{State: ChannelOrderPaid, ChannelOrderID: txid, PaidMinor: total}, nil
}
