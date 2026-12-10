package support

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

var (
	queueMaxWait      = 10 * time.Minute
	queueWaitPerAgent = 120 * time.Second
)

func (s *Store) queueEstimateHandler(w http.ResponseWriter, r *http.Request) {
	tenantID := sessionScopeTenant(r)
	if tenantID == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "identity required")
		return
	}
	estimate, err := s.QueueEstimate(r.Context(), tenantID, r.URL.Query().Get("skill_group"), time.Now())
	if err != nil {
		s.databaseError(w, "queue estimate", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"wait_seconds": estimate})
}

// QueueEstimate returns a bounded wait forecast for a skill group.
func (s *Store) QueueEstimate(ctx context.Context, tenantID, skillGroup string, now time.Time) (int, error) {
	if tenantID == "" {
		return 0, errInvalidInput
	}
	var waiters, agents int
	if err := s.pool.QueryRow(ctx, `SELECT count(*)::int FROM `+s.table("support_sessions")+
		` WHERE tenant_id = $1 AND status = $2 AND deleted_at IS NULL
		  AND ($3 = '' OR skill_group = $3)`, tenantID, int16(SessionStatusQueued), skillGroup).Scan(&waiters); err != nil {
		return 0, err
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*)::int FROM `+s.table("support_agents")+
		` WHERE tenant_id = $1 AND status = $2
		  AND ($3 = '' OR $3 = ANY(skill_groups))
		  AND (last_seen_at IS NULL OR last_seen_at > $4)`,
		tenantID, int16(AgentStatusOnline), skillGroup, now.Add(-agentHeartbeatTimeout)).Scan(&agents); err != nil {
		return 0, err
	}
	maxWait := int(queueMaxWait / time.Second)
	if agents == 0 || waiters == 0 {
		if waiters == 0 {
			return 0, nil
		}
		return maxWait, nil
	}
	rounds := (waiters + agents - 1) / agents
	estimate := rounds * int(queueWaitPerAgent/time.Second)
	if estimate > maxWait {
		estimate = maxWait
	}
	return estimate, nil
}

// ExpireQueued ends sessions that exceeded cs.queue.max_wait_min and audits them.
func (s *Store) ExpireQueued(ctx context.Context, now time.Time) (int, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, tenant_id FROM `+s.table("support_sessions")+
		` WHERE status = $1 AND queued_at < $2 AND deleted_at IS NULL`,
		int16(SessionStatusQueued), now.Add(-queueMaxWait))
	if err != nil {
		return 0, err
	}
	type queued struct{ id, tenant string }
	due := make([]queued, 0)
	for rows.Next() {
		var item queued
		if err := rows.Scan(&item.id, &item.tenant); err != nil {
			rows.Close()
			return 0, err
		}
		due = append(due, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	expired := 0
	for _, item := range due {
		tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			return expired, err
		}
		var status int16
		if err := tx.QueryRow(ctx, `SELECT status FROM `+s.table("support_sessions")+
			` WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL FOR UPDATE`, item.tenant, item.id).Scan(&status); err != nil {
			tx.Rollback(ctx)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			return expired, err
		}
		if status != SessionStatusQueued {
			tx.Rollback(ctx)
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE `+s.table("support_sessions")+`
			SET status = $1, ended_at = now() WHERE tenant_id = $2 AND id = $3`,
			int16(SessionStatusExpired), item.tenant, item.id); err != nil {
			tx.Rollback(ctx)
			return expired, err
		}
		if err := s.auditTx(ctx, tx, item.tenant, item.id, ActorSystem, "system", "queue_expired", map[string]any{
			"max_wait_minutes": queueMaxWait.Minutes(),
		}); err != nil {
			tx.Rollback(ctx)
			return expired, err
		}
		if err := tx.Commit(ctx); err != nil {
			return expired, err
		}
		expired++
	}
	return expired, nil
}
