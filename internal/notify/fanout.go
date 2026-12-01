package notify

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const fanoutEventTimeout = 5 * time.Second

// FanoutPools contains the domain and notification databases used by Fanout.
type FanoutPools struct {
	Deposit, Withdraw, Game, Notify *pgxpool.Pool
}

// Fanout projects terminal domain events into idempotent in-app messages.
type Fanout struct {
	pools  FanoutPools
	sender *InAppSender
}

// NewFanout creates a terminal-event fanout. The clock is reserved for callers
// that supply scheduled scan windows; Run uses its explicit since cutoff.
func NewFanout(p FanoutPools, _ func() time.Time) *Fanout {
	return &Fanout{pools: p, sender: NewInAppSender(p.Notify)}
}

type terminalEvent struct {
	tenantID, userID, orderID, currency string
	amountMinor                         int64
	status                              int64
}

// Run delivers newly observed terminal events at or after since and all
// refunded withdrawals, which have no refund timestamp. Each event commits
// independently, so a failure leaves earlier deliveries durable and a later
// run can safely resume without duplicating them.
func (f *Fanout) Run(ctx context.Context, since time.Time) (int, error) {
	added := 0
	if err := f.runDeposits(ctx, since.UTC(), &added); err != nil {
		return added, err
	}
	if err := f.runWithdrawals(ctx, since.UTC(), &added); err != nil {
		return added, err
	}
	if err := f.runBets(ctx, since.UTC(), &added); err != nil {
		return added, err
	}
	return added, nil
}

func (f *Fanout) runDeposits(ctx context.Context, since time.Time, added *int) error {
	rows, err := f.pools.Deposit.Query(ctx, `SELECT tenant_id, user_id, id, amount_minor, currency, status
		FROM deposit_orders WHERE status=4 AND COALESCE(credited_at,created_at) >= $1
		ORDER BY COALESCE(credited_at,created_at), id`, since)
	if err != nil {
		return fmt.Errorf("notify: scan terminal deposits: %w", err)
	}
	events, err := scanTerminalEvents(rows)
	if err != nil {
		return err
	}
	for _, event := range events {
		inserted, err := f.send(ctx, event, "deposit", event.orderID+":credited", "Deposit credited")
		if err != nil {
			return err
		}
		if inserted {
			*added++
		}
	}
	return nil
}

func (f *Fanout) runWithdrawals(ctx context.Context, since time.Time, added *int) error {
	rows, err := f.pools.Withdraw.Query(ctx, `SELECT tenant_id, user_id, id, amount_minor, currency, status
		FROM withdrawal_orders WHERE (status=5 AND COALESCE(paid_at,created_at) >= $1) OR status=7
		ORDER BY COALESCE(paid_at,created_at), id`, since)
	if err != nil {
		return fmt.Errorf("notify: scan terminal withdrawals: %w", err)
	}
	events, err := scanTerminalEvents(rows)
	if err != nil {
		return err
	}
	for _, event := range events {
		subject := "Withdrawal paid"
		if event.status == 7 {
			subject = "Withdrawal refunded"
		}
		inserted, err := f.send(ctx, event, "withdraw", fmt.Sprintf("%s:%d", event.orderID, event.status), subject)
		if err != nil {
			return err
		}
		if inserted {
			*added++
		}
	}
	return nil
}

func (f *Fanout) runBets(ctx context.Context, since time.Time, added *int) error {
	rows, err := f.pools.Game.Query(ctx, `SELECT tenant_id, user_id, id, total_stake_minor, currency, status
		FROM bets WHERE status=4 AND COALESCE(settled_at,placed_at) >= $1
		ORDER BY COALESCE(settled_at,placed_at), id`, since)
	if err != nil {
		return fmt.Errorf("notify: scan terminal bets: %w", err)
	}
	events, err := scanTerminalEvents(rows)
	if err != nil {
		return err
	}
	for _, event := range events {
		inserted, err := f.send(ctx, event, "bet", event.orderID+":settled", "Bet settled")
		if err != nil {
			return err
		}
		if inserted {
			*added++
		}
	}
	return nil
}

func scanTerminalEvents(rows pgx.Rows) ([]terminalEvent, error) {
	defer rows.Close()
	var events []terminalEvent
	for rows.Next() {
		var event terminalEvent
		if err := rows.Scan(&event.tenantID, &event.userID, &event.orderID, &event.amountMinor, &event.currency, &event.status); err != nil {
			return nil, fmt.Errorf("notify: scan terminal event: %w", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("notify: iterate terminal events: %w", err)
	}
	return events, nil
}

func (f *Fanout) send(ctx context.Context, event terminalEvent, topic, suffix, subject string) (bool, error) {
	txCtx, cancel := context.WithTimeout(ctx, fanoutEventTimeout)
	defer cancel()
	tx, err := f.pools.Notify.Begin(txCtx)
	if err != nil {
		return false, fmt.Errorf("notify: begin fanout event: %w", err)
	}
	defer tx.Rollback(context.Background())
	inserted, err := f.sender.SendInTxOnce(txCtx, tx, Message{
		TenantID: event.tenantID, UserID: event.userID,
		EventID: topic + ":" + suffix, EventKey: event.orderID,
		Topic: topic, TemplateCode: topic, Locale: "en-US", Subject: subject, Body: subject,
		Payload: map[string]any{
			"order_id": event.orderID, "amount_minor": event.amountMinor,
			"currency": event.currency, "status": event.status,
		},
	})
	if err != nil {
		return false, fmt.Errorf("notify: send fanout event %s:%s: %w", topic, event.orderID, err)
	}
	if err := tx.Commit(txCtx); err != nil {
		return false, fmt.Errorf("notify: commit fanout event %s:%s: %w", topic, event.orderID, err)
	}
	return inserted, nil
}
