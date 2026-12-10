package cms

import (
	"context"
	"encoding/json"
	"time"
)

type scheduleSpec struct {
	StartAt     string `json:"start_at"`
	EndAt       string `json:"end_at"`
	Timezone    string `json:"timezone"`
	GrayPercent *int   `json:"gray_percent"`
}

// ApplyScheduled flips SCHEDULED content to PUBLISHED when its start_at has
// arrived and to EXPIRED when end_at has passed (CMS-007/008). Called by a
// scheduler job; returns the number of rows changed. Time comparison is in
// UTC (timestamps stored UTC; timezone is a display concern).
func (s *Store) ApplyScheduled(ctx context.Context, tenantID string) (int, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, schedule::text FROM content_items
		WHERE tenant_id=$1 AND status=$2`, tenantID, ContentScheduled)
	if err != nil {
		return 0, err
	}
	type job struct {
		id string
		to ContentStatus
	}
	var jobs []job
	now := time.Now().UTC()
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return 0, err
		}
		var sp scheduleSpec
		if err := json.Unmarshal([]byte(raw), &sp); err != nil {
			continue
		}
		start, e1 := time.Parse(time.RFC3339, sp.StartAt)
		end, e2 := time.Parse(time.RFC3339, sp.EndAt)
		if e1 == nil && !now.Before(start) {
			if e2 == nil && !now.Before(end) {
				jobs = append(jobs, job{id, ContentExpired})
			} else {
				jobs = append(jobs, job{id, ContentPublished})
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	changed := 0
	for _, j := range jobs {
		tag, err := s.pool.Exec(ctx, `UPDATE content_items SET status=$1 WHERE id=$2 AND tenant_id=$3`, j.to, j.id, tenantID)
		if err != nil {
			return changed, err
		}
		changed += int(tag.RowsAffected())
	}
	return changed, nil
}

// IsGrayEligible applies percentage gray rollout deterministically by a hash
// of userID (CMS-008). A nil/zero percent means 0%; 100 means everyone.
func (s *Store) IsGrayEligible(percent int, userID string) bool {
	if percent >= 100 {
		return true
	}
	if percent <= 0 {
		return false
	}
	var h uint32 = 2166136261
	for _, b := range []byte(userID) {
		h ^= uint32(b)
		h *= 16777619
	}
	return int(h%100) < percent
}
