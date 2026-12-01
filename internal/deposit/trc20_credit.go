package deposit

import (
	"context"
	"errors"
	"fmt"
	"math"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
)

func trc20OrderKey(orderID string) string { return "trc20:" + orderID }

const trc20ChannelSQL = `c.type = 'crypto' AND c.currency = 'USDT'`

// Match the persisted binding (including custom channel IDs), or the reserved
// legacy collection channel. A third-party crypto channel is not TRC20 merely
// because its settlement currency is USDT. Non-chain fixtures may predate 007.
// A missing payment_channels relation classifies as non-chain so the ordinary
// path surfaces its own wrapped error instead of a pre-emptive classify failure.
func isTRC20Order(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, orderID, tenantID, channelID string) (bool, error) {
	var legacy, hasAddressTable, hasChannels bool
	err := db.QueryRow(ctx, `SELECT to_regclass('payment_channels') IS NOT NULL, to_regclass('deposit_addresses') IS NOT NULL`).
		Scan(&hasChannels, &hasAddressTable)
	if err != nil {
		return false, err
	}
	if !hasChannels {
		return false, nil
	}
	err = db.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM payment_channels c WHERE c.type='crypto' AND (c.id='usdt_trc20' OR c.code='usdt_trc20')
		AND (c.id=$3 OR EXISTS (SELECT 1 FROM deposit_orders o WHERE o.id=$1 AND o.tenant_id=$2 AND o.channel_id=c.id)))`,
		orderID, tenantID, channelID).Scan(&legacy)
	if err != nil || legacy || !hasAddressTable {
		return legacy, err
	}
	var bound bool
	err = db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM deposit_addresses
		WHERE order_id=$1 AND tenant_id=$2 AND chain='trc20')`, orderID, tenantID).Scan(&bound)
	return bound, err
}

const unhandledChainTransferSQL = `
	NOT EXISTS (SELECT 1 FROM trc20_receipt_transfers r
		WHERE (r.chain,r.txid,r.log_index) = (t.chain,t.txid,t.log_index))
	AND NOT EXISTS (SELECT 1 FROM deposit_diffs d
		WHERE (d.chain,d.txid,d.log_index) = (t.chain,t.txid,t.log_index))`

// Without unseen evidence or a pending frozen credit, a chain order needs no
// work. In particular, unpaid orders must not starve late events at the limit.
const chainSweepCandidates = `
	SELECT o.id, o.tenant_id, o.channel_id, o.created_at
	FROM deposit_orders o
	JOIN deposit_addresses a ON a.order_id=o.id AND a.tenant_id=o.tenant_id AND a.chain='trc20'
	WHERE o.channel_id = ANY($2::text[]) AND (
		(o.status=3 AND EXISTS (SELECT 1 FROM trc20_deposit_receipts r WHERE r.order_id=o.id))
		OR EXISTS (SELECT 1 FROM chain_transfers t
			WHERE t.tenant_id=o.tenant_id AND t.chain=a.chain AND t.address=a.address
			  AND t.currency=o.currency AND t.confirmed AND ` + unhandledChainTransferSQL + `))`

type chainTransferEvidence struct {
	txid   string
	index  int
	amount int64
}

// prepareTRC20Callback freezes an order and its exact event set atomically,
// before any call to the ledger. The status transition and the receipt commit
// together so the retry cannot miss the order after an ambiguous ledger post.
func (s *Store) prepareTRC20Callback(ctx context.Context, tenantID, channelID, orderID string) (QueryResult, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return QueryResult{}, err
	}
	defer tx.Rollback(ctx)
	var address, userID, currency string
	var status int16
	var amount, fee int64
	var expired, hasKey bool
	err = tx.QueryRow(ctx, `
		SELECT a.address, o.user_id, o.currency, o.status, o.amount_minor, o.fee_minor,
			o.expires_at <= clock_timestamp(), o.channel_order_id IS NOT NULL
		FROM deposit_orders o
		JOIN payment_channels c ON c.id=o.channel_id AND c.tenant_id=o.tenant_id
		JOIN deposit_addresses a ON a.order_id=o.id AND a.tenant_id=o.tenant_id AND a.chain='trc20'
		WHERE o.id=$1 AND o.tenant_id=$2 AND o.channel_id=$3 AND o.currency='USDT' AND `+trc20ChannelSQL+`
		FOR UPDATE OF o`, orderID, tenantID, channelID).Scan(&address, &userID, &currency, &status, &amount, &fee, &expired, &hasKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return QueryResult{State: ChannelOrderNotFound}, nil
	}
	if err != nil {
		return QueryResult{}, err
	}

	var received, credit int64
	var key string
	err = tx.QueryRow(ctx, `SELECT channel_order_id, received_minor, credit_minor FROM trc20_deposit_receipts WHERE order_id=$1`, orderID).
		Scan(&key, &received, &credit)
	frozen := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return QueryResult{}, err
	}
	rows, err := tx.Query(ctx, `
		SELECT t.txid, t.log_index, t.amount_minor FROM chain_transfers t
		WHERE t.tenant_id=$1 AND t.chain='trc20' AND t.address=$2 AND t.currency=$3 AND t.confirmed
		  AND `+unhandledChainTransferSQL+` ORDER BY t.txid,t.log_index`, tenantID, address, currency)
	if err != nil {
		return QueryResult{}, err
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (e chainTransferEvidence, err error) {
		err = row.Scan(&e.txid, &e.index, &e.amount)
		return
	})
	if err != nil {
		return QueryResult{}, err
	}

	result := QueryResult{State: ChannelOrderPending}
	if frozen || expired || (status != 1 && status != 2) || hasKey {
		reason := "TRC20_TERMINAL"
		switch {
		case frozen:
			reason = "TRC20_AFTER_FREEZE"
		case status == 3 || ((status == 1 || status == 2) && hasKey):
			reason = "TRC20_LEGACY_UNVERIFIED"
		case (status == 1 || status == 2) && expired:
			reason = "TRC20_EXPIRED"
		}
		for _, e := range events {
			if err := recordTRC20EventDiff(ctx, tx, tenantID, channelID, orderID, userID, currency, reason, e); err != nil {
				return QueryResult{}, err
			}
		}
		if frozen && status == 3 && credit > 0 {
			result = QueryResult{State: ChannelOrderPaid, ChannelOrderID: key, PaidMinor: received}
		}
	} else if len(events) > 0 {
		for _, e := range events {
			if e.amount > math.MaxInt64-received {
				return QueryResult{}, errors.New("TRC20 receipt amount overflow")
			}
			received += e.amount
		}
		key = trc20OrderKey(orderID)
		if received == amount {
			credit = amount - fee
		}
		if received == amount && credit <= 0 {
			// The fee consumes the whole receipt: nothing can be credited and a
			// zero-credit freeze would contradict the settlement invariant. Park
			// the order with traceable event diffs so ops sees the full picture.
			for _, e := range events {
				if err := recordTRC20EventDiff(ctx, tx, tenantID, channelID, orderID, userID, currency, "TRC20_ZERO_CREDIT", e); err != nil {
					return QueryResult{}, err
				}
			}
			if _, err := tx.Exec(ctx, `UPDATE deposit_orders SET status = 7 WHERE id = $1`, orderID); err != nil {
				return QueryResult{}, err
			}
			if err := tx.Commit(ctx); err != nil {
				return QueryResult{}, err
			}
			return result, nil
		}
		if err := freezeTRC20Receipt(ctx, tx, tenantID, channelID, orderID, userID, currency, address, key, amount, received, credit, events); err != nil {
			return QueryResult{}, err
		}
		result = QueryResult{State: ChannelOrderPaid, ChannelOrderID: key, PaidMinor: received}
	}
	if err := tx.Commit(ctx); err != nil {
		return QueryResult{}, err
	}
	return result, nil
}

func freezeTRC20Receipt(ctx context.Context, tx pgx.Tx, tenantID, channelID, orderID, userID, currency, address, key string, amount, received, credit int64, events []chainTransferEvidence) error {
	for _, e := range events {
		if _, err := tx.Exec(ctx, `INSERT INTO trc20_receipt_transfers (chain,txid,log_index,order_id,amount_minor)
			VALUES ('trc20',$1,$2,$3,$4)`, e.txid, e.index, orderID, e.amount); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO trc20_deposit_receipts (order_id,tenant_id,channel_id,channel_order_id,user_id,
			currency,address,amount_minor,received_minor,credit_minor)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, orderID, tenantID, channelID, key, userID, currency, address, amount, received, credit); err != nil {
		return err
	}
	status := 3
	if received != amount {
		status = 7
		if _, err := tx.Exec(ctx, `INSERT INTO deposit_diffs (tenant_id,type,order_id,user_id,channel_id,
			channel_order_id,platform_minor,channel_minor,diff_minor,currency)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT DO NOTHING`, tenantID,
			DiffTypeAmountMismatch, orderID, userID, channelID, key, amount, received, amount-received, currency); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `UPDATE deposit_orders SET status=$2, channel_order_id=$3,
		paid_at=CASE WHEN $2::smallint=3 THEN now() ELSE paid_at END WHERE id=$1`, orderID, status, key)
	return err
}

func (s *Store) processTRC20Callback(ctx context.Context, lg *ledger.Store, tenantID, channelID, channelOrderID, orderID, eventType string, amountMinor int64) error {
	if eventType != "paid" || channelOrderID != trc20OrderKey(orderID) {
		return errors.New("deposit: TRC20 requires a matching frozen paid receipt")
	}
	var userID, currency string
	var received, credit int64
	var status int16
	err := s.pool.QueryRow(ctx, `
		SELECT r.user_id,r.currency,r.received_minor,r.credit_minor,o.status
		FROM trc20_deposit_receipts r JOIN deposit_orders o ON o.id=r.order_id
		WHERE r.order_id=$1 AND r.tenant_id=$2 AND r.channel_id=$3 AND r.channel_order_id=$4
		  AND o.tenant_id=r.tenant_id AND o.channel_id=r.channel_id AND o.channel_order_id=r.channel_order_id`,
		orderID, tenantID, channelID, channelOrderID).Scan(&userID, &currency, &received, &credit, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New("deposit: TRC20 requires a matching frozen paid receipt")
	}
	if err != nil {
		return fmt.Errorf("deposit: read frozen TRC20 receipt: %w", err)
	}
	if received != amountMinor {
		return ErrCallbackAmountMismatch
	}
	if err := s.claimCallback(ctx, tenantID, channelID, channelOrderID, orderID, eventType); err != nil {
		return err
	}
	if credit == 0 {
		s.markCallback(ctx, channelID, channelOrderID, eventType, 2, 2)
		return ErrCallbackAmountMismatch
	}
	switch status {
	case 4:
		s.markCallback(ctx, channelID, channelOrderID, eventType, 1, 3)
		return nil
	case 3:
		return s.creditOrder(ctx, lg, tenantID, orderID, userID, currency, credit)
	default:
		return fmt.Errorf("deposit: frozen TRC20 order in status %d; cannot credit", status)
	}
}
