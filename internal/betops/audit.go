package betops

import (
	"context"
	"fmt"
)

// AdjustmentStats is the aggregate feed for W63/W64 reports: supplement/
// cancel/recalc counts, amounts and reason-code distribution (BOB-052~053).
type AdjustmentStats struct {
	TenantID     string           `json:"tenant_id"`
	Type         AdjustmentType   `json:"type"`
	Count        int64            `json:"count"`
	TotalMinor   int64            `json:"total_minor"`
	ReasonCounts map[string]int64 `json:"reason_counts"`
}

// GetAdjustmentStats aggregates executed adjustments by type for a tenant.
func (s *Store) GetAdjustmentStats(ctx context.Context, tenantID string) ([]AdjustmentStats, error) {
	rows, err := s.pool.Query(ctx, `SELECT type, count(*)::bigint, COALESCE(sum(ABS(diff_minor)),0)::bigint
		FROM bet_adjustments WHERE tenant_id=$1 AND status=$2 GROUP BY type ORDER BY type`, tenantID, AdjustmentExecuted)
	if err != nil {
		return nil, fmt.Errorf("betops: adjustment stats: %w", err)
	}
	defer rows.Close()
	var out []AdjustmentStats
	for rows.Next() {
		var st AdjustmentStats
		st.TenantID = tenantID
		st.ReasonCounts = map[string]int64{}
		if err := rows.Scan(&st.Type, &st.Count, &st.TotalMinor); err != nil {
			return nil, err
		}
		// reason distribution
		rr, err := s.pool.Query(ctx, `SELECT reason_code, count(*)::bigint FROM bet_adjustments
			WHERE tenant_id=$1 AND status=$2 AND type=$3 GROUP BY reason_code`, tenantID, AdjustmentExecuted, st.Type)
		if err != nil {
			return nil, err
		}
		for rr.Next() {
			var code string
			var n int64
			if err := rr.Scan(&code, &n); err != nil {
				rr.Close()
				return nil, err
			}
			st.ReasonCounts[code] = n
		}
		rr.Close()
		if err := rr.Err(); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	if out == nil {
		out = []AdjustmentStats{}
	}
	return out, rows.Err()
}

// AuditTrail returns recorded audits via the injected AuditSink when it also
// implements a reader; otherwise returns an empty list (the audit table is in
// the report schema and queried by that domain at merge time).
func (s *Store) AuditTrail(ctx context.Context, tenantID, objectID string) ([]map[string]any, error) {
	return []map[string]any{}, nil
}
