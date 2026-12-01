package deposit

import (
	"context"
	"fmt"
	"time"

	"bcgame/internal/ledger"
)

// SweepStats reports the per-order outcomes of one SweepOpenDeposits run.
type SweepStats struct {
	Scanned int `json:"scanned"`
	Queried int `json:"queried"`
	Paid    int `json:"paid"`
	Closed  int `json:"closed"`
	Pending int `json:"pending"`
	Errors  int `json:"errors"`
	// Truncated counts chain tenants whose sweep candidates did not all fit in
	// this round's LIMIT. Their sweep heartbeat is withheld: an idle-looking
	// round that never reached the chain backlog is not proof of a healthy
	// settlement loop.
	Truncated int `json:"truncated"`
}

// SweepOpenDeposits reconciles open (待支付/支付中) deposit orders against the
// channel's authoritative state (12 号 DEP-024). Callbacks remain the primary
// credit path; this sweep is the fallback for missing callbacks.
//
// A paid result is replayed through ProcessCallback, the only credit path, so
// idempotency, mismatch parking and the diff pool are all inherited. The
// channel order id is persisted first; when the adapter provides none, a
// synthetic "query:<order_id>" key keeps the callback claim off empty strings.
// A failed result conditionally closes the order (1/2 → 6); pending/not-found
// results leave the order for the next sweep.
//
// A channel without a registered adapter, or a failing query, counts as Errors
// and never stops the rest of the batch. The last per-order error is returned
// alongside the stats so callers can alert without losing the counters.
func (s *Store) SweepOpenDeposits(ctx context.Context, lg *ledger.Store, adapters map[string]Adapter, limit int) (SweepStats, error) {
	if limit <= 0 {
		limit = 100
	}
	var chainChannels []string
	for id, adapter := range adapters {
		if a, ok := adapter.(*TRC20Adapter); ok && a != nil && a.chain == ChainTRC20 {
			chainChannels = append(chainChannels, id)
		}
	}
	// The sweep heartbeat proves that this service settles chain orders. It is
	// recorded for every tenant that owns a configured chain channel once the
	// round's own queries ran clean, even when the round had no candidates: an
	// idle settlement loop is still healthy. A round that left this tenant's
	// chain candidates outside its LIMIT proves nothing, so the heartbeat is
	// withheld and the truncation counted in SweepStats.Truncated. Third-party
	// channel errors belong to that provider and never suppress a chain tenant's
	// heartbeat.
	chainTenants := make(map[string]bool)
	// chainCandidates is the per-tenant count of chain orders that need sweep
	// work this round (unhandled evidence or an unfinalized receipt), counted
	// before the batch query so a LIMIT truncation cannot hide the backlog.
	chainCandidates := make(map[string]int)
	if len(chainChannels) != 0 {
		rows, err := s.pool.Query(ctx,
			`SELECT tenant_id FROM payment_channels WHERE id = ANY($1::text[])`, chainChannels)
		if err != nil {
			return SweepStats{}, fmt.Errorf("deposit: scan chain channels: %w", err)
		}
		for rows.Next() {
			var tenantID string
			if err := rows.Scan(&tenantID); err != nil {
				rows.Close()
				return SweepStats{}, fmt.Errorf("deposit: scan chain channel row: %w", err)
			}
			chainTenants[tenantID] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return SweepStats{}, fmt.Errorf("deposit: iterate chain channel rows: %w", err)
		}
		// $1 and $2 are both the chain channel set: the redundant outer filter
		// only keeps the reused candidate SQL's $1 placeholder typeable.
		crows, err := s.pool.Query(ctx,
			`SELECT candidates.tenant_id, count(*) FROM (`+chainSweepCandidates+`) candidates
			 WHERE candidates.channel_id = ANY($1::text[]) GROUP BY candidates.tenant_id`,
			chainChannels, chainChannels)
		if err != nil {
			return SweepStats{}, fmt.Errorf("deposit: count chain sweep candidates: %w", err)
		}
		for crows.Next() {
			var tenantID string
			var count int
			if err := crows.Scan(&tenantID, &count); err != nil {
				crows.Close()
				return SweepStats{}, fmt.Errorf("deposit: read chain sweep candidate row: %w", err)
			}
			chainCandidates[tenantID] = count
		}
		crows.Close()
		if err := crows.Err(); err != nil {
			return SweepStats{}, fmt.Errorf("deposit: iterate chain sweep candidate rows: %w", err)
		}
	}
	chainFailed := make(map[string]bool)
	// chainQueried counts the chain orders this round actually dispatched for a
	// tenant. Compared against the pre-round candidate snapshot it detects a
	// batch truncated by LIMIT before the chain backlog was reached.
	chainQueried := make(map[string]int)
	query := `SELECT id, tenant_id, channel_id FROM deposit_orders
		WHERE status IN (1, 2) AND expires_at > now() - interval '24 hours'
		ORDER BY created_at, id LIMIT $1`
	args := []any{limit}
	if len(chainChannels) != 0 {
		query = `SELECT id, tenant_id, channel_id FROM (
			SELECT id, tenant_id, channel_id, created_at FROM deposit_orders
			WHERE status IN (1, 2) AND expires_at > now() - interval '24 hours'
			  AND NOT (channel_id = ANY($2::text[]))
			UNION ALL ` + chainSweepCandidates + `
		) candidates ORDER BY created_at, id LIMIT $1`
		args = append(args, chainChannels)
	}
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return SweepStats{}, fmt.Errorf("deposit: scan open orders: %w", err)
	}
	type openOrder struct {
		orderID, tenantID, channelID string
	}
	var open []openOrder
	for rows.Next() {
		var o openOrder
		if err := rows.Scan(&o.orderID, &o.tenantID, &o.channelID); err != nil {
			rows.Close()
			return SweepStats{}, fmt.Errorf("deposit: scan open row: %w", err)
		}
		open = append(open, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return SweepStats{}, fmt.Errorf("deposit: iterate open rows: %w", err)
	}

	var (
		stats   SweepStats
		lastErr error
	)
	for _, o := range open {
		stats.Scanned++
		adapter, ok := adapters[o.channelID]
		if !ok || adapter == nil {
			stats.Errors++
			lastErr = fmt.Errorf("deposit: no adapter for channel %s", o.channelID)
			continue
		}
		stats.Queried++
		var result QueryResult
		var err error
		chain, isTRC20 := adapter.(*TRC20Adapter)
		isTRC20 = isTRC20 && chain != nil && chain.chain == ChainTRC20
		if isTRC20 {
			chainQueried[o.tenantID]++
			result, err = s.prepareTRC20Callback(ctx, o.tenantID, o.channelID, o.orderID)
		} else {
			result, err = adapter.QueryOrder(ctx, o.channelID, o.orderID)
		}
		if err != nil {
			stats.Errors++
			lastErr = fmt.Errorf("deposit: query order %s: %w", o.orderID, err)
			if isTRC20 {
				chainFailed[o.tenantID] = true
			}
			continue
		}

		switch result.State {
		case ChannelOrderPaid:
			channelOrderID := result.ChannelOrderID
			if channelOrderID == "" {
				// Synthetic idempotency key so the callback claim never sees an
				// empty channel_order_id (the unique index skips NULL only).
				channelOrderID = "query:" + o.orderID
			}
			if !isTRC20 {
				if _, err := s.pool.Exec(ctx, `
					UPDATE deposit_orders SET channel_order_id = $1
					WHERE id = $2 AND tenant_id = $3 AND channel_order_id IS NULL`,
					channelOrderID, o.orderID, o.tenantID); err != nil {
					stats.Errors++
					lastErr = fmt.Errorf("deposit: record channel order id for %s: %w", o.orderID, err)
					continue
				}
			}
			if err := s.ProcessCallback(ctx, lg, o.tenantID, o.channelID, channelOrderID, o.orderID, "paid", result.PaidMinor); err != nil {
				// Amount mismatches park the order and write the diff before
				// returning; surface the error and keep sweeping.
				stats.Errors++
				lastErr = err
				if isTRC20 {
					chainFailed[o.tenantID] = true
				}
				continue
			}
			stats.Paid++

		case ChannelOrderFailed:
			tag, err := s.pool.Exec(ctx, `
				UPDATE deposit_orders SET status = 6
				WHERE id = $1 AND tenant_id = $2 AND status IN (1, 2)`,
				o.orderID, o.tenantID)
			if err != nil {
				stats.Errors++
				lastErr = fmt.Errorf("deposit: close failed order %s: %w", o.orderID, err)
				if isTRC20 {
					chainFailed[o.tenantID] = true
				}
				continue
			}
			if tag.RowsAffected() > 0 {
				stats.Closed++
			} else {
				// A concurrent callback settled the order first.
				stats.Pending++
			}

		default: // ChannelOrderPending, ChannelOrderNotFound, unknown states
			stats.Pending++
		}
	}
	for tenantID := range chainTenants {
		if chainFailed[tenantID] {
			continue
		}
		// A round whose LIMIT cut this tenant's chain candidates out of the
		// batch settled nothing on chain: withholding the heartbeat keeps the
		// gate honest while the backlog drains in later rounds.
		if chainQueried[tenantID] < chainCandidates[tenantID] {
			stats.Truncated++
			continue
		}
		detail := fmt.Sprintf("scanned=%d queried=%d paid=%d closed=%d pending=%d",
			stats.Scanned, stats.Queried, stats.Paid, stats.Closed, stats.Pending)
		if stats.Truncated > 0 {
			detail += fmt.Sprintf(" truncated=%d", stats.Truncated)
		}
		// A heartbeat write failure says nothing about this round's settlement;
		// it only means the next gate check may go stale, so it counts as an
		// error without disturbing the credit path or lastErr.
		if err := s.RecordChainHeartbeat(ctx, tenantID, HeartbeatSweep, time.Now().UTC(), detail); err != nil {
			stats.Errors++
		}
	}
	return stats, lastErr
}
