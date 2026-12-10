package betops

import (
	"context"
	"fmt"
)

// CheckSupplementAlerts detects BOB-053 anomalies:
//   - same round with more than AutoAlertCount executed supplements;
//   - supplement count for a tenant in the last hour above the threshold.
//
// Alerts are emitted through the injected AlertSink (a no-op when absent), so
// this function is safe to call from a scheduler job with no wiring.
func (s *Store) CheckSupplementAlerts(ctx context.Context, tenantID string) (int, error) {
	rows, err := s.pool.Query(ctx, `SELECT b.round_id, count(*)::int AS n
		FROM bet_adjustments a JOIN bets b ON b.id=a.bet_id
		WHERE a.tenant_id=$1 AND a.type='supplement' AND a.status=$2
		  AND a.created_at > now() - interval '1 hour'
		GROUP BY b.round_id HAVING count(*) > $3`, tenantID, AdjustmentExecuted, s.cfg.AutoAlertCount)
	if err != nil {
		return 0, fmt.Errorf("betops: supplement alerts: %w", err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var round string
		var n int
		if err := rows.Scan(&round, &n); err != nil {
			return count, err
		}
		if s.alerts != nil {
			_ = s.alerts.Alert(ctx, tenantID, "BOB_SUPPLEMENT_SURGE", "round "+round,
				fmt.Sprintf("%d supplements in the last hour (threshold %d)", n, s.cfg.AutoAlertCount))
		}
		count++
	}
	return count, rows.Err()
}
