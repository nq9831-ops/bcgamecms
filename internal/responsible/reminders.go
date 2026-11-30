package responsible

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/oklog/ulid/v2"
)

// Reminder kinds written to rg_reminders.kind.
const (
	reminderKindOnlineTime = "online_time"
	reminderKindLoss       = "loss"
)

// ErrReminderNotFound reports an acknowledgement of a reminder that does not
// belong to the tenant and user.
var ErrReminderNotFound = errors.New("responsible: reminder not found")

// onlinePeriodKey is the rg_reminders.period_key of the online-time reminder of
// one client session.
func onlinePeriodKey(sessionID string) string { return "online:" + sessionID }

// lossPeriodKey is the rg_reminders.period_key of the loss reminder of one UTC
// day and currency.
func lossPeriodKey(day time.Time, currency string) string {
	return "loss:" + day.UTC().Format("2006-01-02") + ":" + currency
}

// reminderExecer is satisfied by both *pgxpool.Pool and pgx.Tx, so reminder
// writes can run inside a locked transaction or on their own.
type reminderExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// insertReminder writes one reminder, relying on the
// (tenant_id, user_id, kind, period_key) unique key for deduplication. It
// reports whether the row was inserted; a conflicting row is left untouched.
func insertReminder(ctx context.Context, q reminderExecer, tenantID, userID, kind, periodKey string, now time.Time) (bool, error) {
	tag, err := q.Exec(ctx, `INSERT INTO rg_reminders
			(id, tenant_id, user_id, kind, period_key, created_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (tenant_id, user_id, kind, period_key) DO NOTHING`,
		ulid.Make().String(), tenantID, userID, kind, periodKey, now)
	if err != nil {
		return false, fmt.Errorf("responsible: insert reminder: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ScanReminders writes one 'loss' reminder per tenant, user and configured
// currency whose settled net loss of the current UTC day reached the threshold
// in Config.LossReminderMinor. Only wagers settled at or after the UTC day
// start count, and wins offset losses: loss is max(-net, 0) over the day's
// settled payout minus stake. Currencies without a positive threshold are
// skipped, and an empty configuration disables the scan entirely.
//
// The (tenant_id, user_id, kind, period_key) unique key with period key
// loss:<UTC date>:<currency> makes repeated runs on the same day idempotent.
// It returns the number of reminders inserted. Any database error aborts the
// scan and is returned to the caller (fail-closed).
func (s *Service) ScanReminders(ctx context.Context) (int, error) {
	currencies := make([]string, 0, len(s.cfg.LossReminderMinor))
	for currency, threshold := range s.cfg.LossReminderMinor {
		if threshold > 0 {
			currencies = append(currencies, currency)
		}
	}
	if len(currencies) == 0 {
		return 0, nil
	}
	sort.Strings(currencies)
	if s.gamePool == nil {
		return 0, errors.New("responsible: game pool is not configured")
	}
	now := s.now()
	dayStart, err := periodStart(now, PeriodDay)
	if err != nil {
		return 0, err
	}
	inserted := 0
	for _, currency := range currencies {
		n, err := s.scanLossReminders(ctx, currency, s.cfg.LossReminderMinor[currency], dayStart, now)
		inserted += n
		if err != nil {
			return inserted, err
		}
	}
	return inserted, nil
}

// scanLossReminders reminds every tenant and user whose settled net loss of
// the day reached threshold in one currency.
func (s *Service) scanLossReminders(ctx context.Context, currency string, threshold int64, dayStart, now time.Time) (int, error) {
	rows, err := s.gamePool.Query(ctx, `SELECT tenant_id, user_id, SUM(payout_minor - stake_minor) AS net_minor
		FROM rg_wager_facts
		WHERE currency=$1 AND settled AND settled_at >= $2
		GROUP BY tenant_id, user_id
		HAVING SUM(payout_minor - stake_minor) < 0`, currency, dayStart)
	if err != nil {
		return 0, fmt.Errorf("responsible: scan loss reminders: %w", err)
	}
	defer rows.Close()
	type lossUser struct{ tenantID, userID string }
	var users []lossUser
	for rows.Next() {
		var (
			u   lossUser
			net int64
		)
		if err := rows.Scan(&u.tenantID, &u.userID, &net); err != nil {
			return 0, fmt.Errorf("responsible: scan loss user: %w", err)
		}
		if lossFromNet(net) >= threshold {
			users = append(users, u)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("responsible: iterate loss users: %w", err)
	}

	inserted := 0
	periodKey := lossPeriodKey(now, currency)
	for _, u := range users {
		ok, err := insertReminder(ctx, s.pool, u.tenantID, u.userID, reminderKindLoss, periodKey, now)
		if err != nil {
			return inserted, err
		}
		if ok {
			inserted++
		}
	}
	return inserted, nil
}

// queryUnackedReminders lists the reminders of a user that have not been
// acknowledged, oldest first.
func queryUnackedReminders(ctx context.Context, q restrictionQuerier, tenantID, userID string) ([]Reminder, error) {
	rows, err := q.Query(ctx, `SELECT id, kind, created_at
		FROM rg_reminders
		WHERE tenant_id=$1 AND user_id=$2 AND ack_at IS NULL
		ORDER BY created_at, id`, tenantID, userID)
	if err != nil {
		return nil, fmt.Errorf("responsible: select reminders: %w", err)
	}
	defer rows.Close()
	var reminders []Reminder
	for rows.Next() {
		var r Reminder
		if err := rows.Scan(&r.ID, &r.Kind, &r.CreatedAt); err != nil {
			return nil, fmt.Errorf("responsible: scan reminder: %w", err)
		}
		reminders = append(reminders, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("responsible: iterate reminders: %w", err)
	}
	return reminders, nil
}

// AckReminder marks a reminder as acknowledged at the service clock. A reminder
// owned by another tenant or user, or one that does not exist, returns
// ErrReminderNotFound; acknowledging twice is a no-op.
func (s *Service) AckReminder(ctx context.Context, tenantID, userID, reminderID string) error {
	if err := validateRestrictionIDs(tenantID, userID); err != nil {
		return err
	}
	if reminderID == "" {
		return fmt.Errorf("%w: reminder id is required", ErrReminderNotFound)
	}
	now := s.now()
	tag, err := s.pool.Exec(ctx, `UPDATE rg_reminders SET ack_at=$4
		WHERE id=$1 AND tenant_id=$2 AND user_id=$3 AND ack_at IS NULL`,
		reminderID, tenantID, userID, now)
	if err != nil {
		return fmt.Errorf("responsible: ack reminder: %w", err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM rg_reminders WHERE id=$1 AND tenant_id=$2 AND user_id=$3)`,
		reminderID, tenantID, userID).Scan(&exists); err != nil {
		return fmt.Errorf("responsible: read reminder: %w", err)
	}
	if !exists {
		return fmt.Errorf("%w: %s", ErrReminderNotFound, reminderID)
	}
	return nil
}
