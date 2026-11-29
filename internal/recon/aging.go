package recon

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const (
	AgeBucket0To7   = "0_7"
	AgeBucket8To30  = "8_30"
	AgeBucket31To60 = "31_60"
	AgeBucket61To90 = "61_90"
	AgeBucket91Plus = "91_plus"
)

// AgingBucket groups open discrepancies by result kind, currency and inclusive
// day-age boundaries. ExposureMinor never mixes currencies.
type AgingBucket struct {
	Kind          string `json:"kind"`
	Currency      string `json:"currency"`
	Bucket        string `json:"bucket"`
	Count         int    `json:"count"`
	ExposureMinor int64  `json:"exposure_minor"`
}

// RecoveryItem is an actionable open discrepancy. Queueing is read-only; it
// never creates a journal, changes an order, or closes a discrepancy.
type RecoveryItem struct {
	Entry
	AgeDays       int    `json:"age_days"`
	ExposureMinor int64  `json:"exposure_minor"`
	Action        string `json:"action"`
}

// ReconAgingReport counts non-matched entries created on or before asOf.
func (s *Store) ReconAgingReport(ctx context.Context, tenantID string, asOf time.Time) ([]AgingBucket, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, fmt.Errorf("recon: tenant_id is required")
	}
	rows, err := s.pool.Query(ctx, `
		SELECT match_result, currency,
		       CASE
		         WHEN as_of - created_at < interval '8 days' THEN '0_7'
		         WHEN as_of - created_at < interval '31 days' THEN '8_30'
		         WHEN as_of - created_at < interval '61 days' THEN '31_60'
		         WHEN as_of - created_at < interval '91 days' THEN '61_90'
		         ELSE '91_plus'
		       END AS age_bucket,
		       count(*),
		       SUM(CASE match_result
		         WHEN 'amount_mismatch' THEN ABS(COALESCE(platform_amount_minor, 0) - COALESCE(channel_amount_minor, 0))
		         WHEN 'channel_only' THEN COALESCE(channel_amount_minor, 0)
		         ELSE COALESCE(platform_amount_minor, 0)
		       END)
		FROM recon_entries
		CROSS JOIN (SELECT $2::timestamptz AS as_of) cutoff
		WHERE tenant_id = $1 AND match_result <> 'matched' AND closed_at IS NULL AND created_at <= as_of
		GROUP BY match_result, currency, age_bucket
		ORDER BY match_result, currency, age_bucket`, tenantID, asOf.UTC())
	if err != nil {
		return nil, fmt.Errorf("recon: aging report: %w", err)
	}
	defer rows.Close()
	buckets := make([]AgingBucket, 0)
	for rows.Next() {
		var bucket AgingBucket
		if err := rows.Scan(&bucket.Kind, &bucket.Currency, &bucket.Bucket, &bucket.Count, &bucket.ExposureMinor); err != nil {
			return nil, fmt.Errorf("recon: scan aging bucket: %w", err)
		}
		buckets = append(buckets, bucket)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("recon: iterate aging buckets: %w", err)
	}
	return buckets, nil
}

// RecoveryQueue returns the oldest actionable discrepancies first. A limit <= 0
// defaults to 100; the caller may bound it further.
func (s *Store) RecoveryQueue(ctx context.Context, tenantID string, limit int) ([]RecoveryItem, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, fmt.Errorf("recon: tenant_id is required")
	}
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, tenant_id, batch_id, platform_order_id, channel_order_id,
		       platform_amount_minor, channel_amount_minor, currency, direction,
		       match_result, deposit_diff_id, created_at, closed_at, closed_by, resolution,
		       GREATEST(0, FLOOR(EXTRACT(EPOCH FROM now() - created_at) / 86400))::bigint,
		       CASE match_result
		         WHEN 'amount_mismatch' THEN ABS(COALESCE(platform_amount_minor, 0) - COALESCE(channel_amount_minor, 0))
		         WHEN 'channel_only' THEN COALESCE(channel_amount_minor, 0)
		         ELSE COALESCE(platform_amount_minor, 0)
		       END
		FROM recon_entries
		WHERE tenant_id = $1 AND match_result <> 'matched' AND closed_at IS NULL AND created_at <= now()
		ORDER BY created_at, id LIMIT $2`, tenantID, limit)
	if err != nil {
		return nil, fmt.Errorf("recon: recovery queue: %w", err)
	}
	defer rows.Close()
	items := make([]RecoveryItem, 0)
	for rows.Next() {
		var item RecoveryItem
		if err := rows.Scan(
			&item.ID, &item.TenantID, &item.BatchID, &item.PlatformOrderID, &item.ChannelOrderID,
			&item.PlatformAmountMinor, &item.ChannelAmountMinor, &item.Currency, &item.Direction,
			&item.MatchResult, &item.DepositDiffID, &item.CreatedAt, &item.ClosedAt, &item.ClosedBy, &item.Resolution,
			&item.AgeDays, &item.ExposureMinor,
		); err != nil {
			return nil, fmt.Errorf("recon: scan recovery item: %w", err)
		}
		switch item.MatchResult {
		case MatchChannelOnly:
			item.Action = "confirm_channel_receipt_and_request_refund"
		case MatchAmountMismatch:
			item.Action = "verify_amount_difference_with_channel"
		case MatchPlatformOnly:
			item.Action = "request_channel_status_or_refund_confirmation"
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("recon: iterate recovery queue: %w", err)
	}
	return items, nil
}
