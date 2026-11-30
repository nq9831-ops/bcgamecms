package responsible

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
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

// insertReminder writes one reminder, relying on the
// (tenant_id, user_id, kind, period_key) unique key for deduplication.
func insertReminder(ctx context.Context, tx pgx.Tx, tenantID, userID, kind, periodKey string, now time.Time) error {
	if _, err := tx.Exec(ctx, `INSERT INTO rg_reminders
			(id, tenant_id, user_id, kind, period_key, created_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (tenant_id, user_id, kind, period_key) DO NOTHING`,
		ulid.Make().String(), tenantID, userID, kind, periodKey, now); err != nil {
		return fmt.Errorf("responsible: insert reminder: %w", err)
	}
	return nil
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
