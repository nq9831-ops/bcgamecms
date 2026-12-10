package support

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// ListSLABreaches returns first-response and resolve breaches for scheduler
// jobs. Reopened tickets remain eligible; resolved/closed tickets do not.
func (u *UserService) ListSLABreaches(ctx context.Context, now time.Time) ([]SLABreach, error) {
	rows, err := u.pool.Query(ctx, `SELECT t.tenant_id, t.id, 'first_response', t.sla_first_response_at,
			COALESCE(s.escalation_level, 0)
		FROM `+u.table("tickets")+` t
		LEFT JOIN `+u.table("ticket_sla_state")+` s
			ON s.tenant_id = t.tenant_id AND s.ticket_id = t.id
		WHERE t.tenant_id IS NOT NULL AND t.status NOT IN ($1,$2)
			AND t.resolved_at IS NULL AND t.first_response_at IS NULL
			AND t.sla_first_response_at < $3
		UNION ALL
		SELECT t.tenant_id, t.id, 'resolve', t.sla_resolve_at,
			COALESCE(s.escalation_level, 0)
		FROM `+u.table("tickets")+` t
		LEFT JOIN `+u.table("ticket_sla_state")+` s
			ON s.tenant_id = t.tenant_id AND s.ticket_id = t.id
		WHERE t.tenant_id IS NOT NULL AND t.status NOT IN ($1,$2)
			AND t.resolved_at IS NULL AND t.sla_resolve_at < $3
		ORDER BY 4`, StatusResolved, StatusClosed, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	breaches := make([]SLABreach, 0)
	for rows.Next() {
		var breach SLABreach
		if err := rows.Scan(&breach.TenantID, &breach.TicketID, &breach.Kind, &breach.DueAt, &breach.EscalationLevel); err != nil {
			return nil, err
		}
		breaches = append(breaches, breach)
	}
	return breaches, rows.Err()
}

// EscalateSLABreaches is idempotent per breach: alerted_at prevents duplicate
// escalation when the scheduler runs repeatedly.
func (u *UserService) EscalateSLABreaches(ctx context.Context, now time.Time) ([]SLABreach, error) {
	breaches, err := u.ListSLABreaches(ctx, now)
	if err != nil {
		return nil, err
	}
	escalated := make([]SLABreach, 0, len(breaches))
	for _, breach := range breaches {
		var level int
		var alertedAt *time.Time
		err := u.pool.QueryRow(ctx, `SELECT escalation_level, alerted_at FROM `+u.table("ticket_sla_state")+
			` WHERE tenant_id=$1 AND ticket_id=$2`, breach.TenantID, breach.TicketID).Scan(&level, &alertedAt)
		if err == pgx.ErrNoRows {
			level, alertedAt = 0, nil
		} else if err != nil {
			return nil, err
		}
		if alertedAt != nil {
			continue
		}
		next := level + 1
		if next > 3 {
			next = 3
		}
		if err := u.EscalateTicket(ctx, breach.TenantID, "system", breach.TicketID, next,
			"SLA breach: "+breach.Kind); err != nil {
			return nil, err
		}
		_, err = u.pool.Exec(ctx, `UPDATE `+u.table("ticket_sla_state")+`
			SET first_breached_at=COALESCE(first_breached_at, CASE WHEN $3='first_response' THEN $4::timestamptz ELSE NULL::timestamptz END),
				resolve_breached_at=COALESCE(resolve_breached_at, CASE WHEN $3='resolve' THEN $4::timestamptz ELSE NULL::timestamptz END),
				alerted_at=$4, updated_at=$4
			WHERE tenant_id=$1 AND ticket_id=$2`, breach.TenantID, breach.TicketID, breach.Kind, now)
		if err != nil {
			return nil, err
		}
		breach.EscalationLevel = next
		escalated = append(escalated, breach)
		if err := u.notify(ctx, "sla_breach", breach.TenantID, breach.TicketID, "system", breach.Kind,
			map[string]any{"due_at": breach.DueAt, "level": next}); err != nil {
			return nil, err
		}
	}
	return escalated, nil
}
