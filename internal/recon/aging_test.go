package recon

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestReconAgingReportBucketBoundariesAndIsolation(t *testing.T) {
	f := setupWithdrawalRecon(t)
	ctx := context.Background()
	asOf := time.Date(2026, 1, 20, 12, 0, 0, 0, time.UTC)
	batchID := insertAgingBatch(t, f)
	for i, days := range []int{7, 8, 30, 31, 60, 61, 90, 91} {
		insertAgingEntry(t, f, batchID, "t1", "amount_mismatch", "CNY", asOf.Add(-time.Duration(days)*24*time.Hour), int64((i+1)*100), nil)
	}
	insertAgingEntry(t, f, batchID, "t1", "channel_only", "USD", asOf.Add(-7*24*time.Hour), 50, nil)
	insertAgingEntry(t, f, batchID, "t1", "platform_only", "CNY", asOf.Add(-8*24*time.Hour), 60, nil)
	closed := asOf.Add(-91 * 24 * time.Hour)
	insertAgingEntry(t, f, batchID, "t1", "channel_only", "CNY", closed, 70, &closed)
	insertAgingEntry(t, f, batchID, "t1", "matched", "CNY", asOf.Add(-91*24*time.Hour), 80, nil)
	insertAgingEntry(t, f, batchID, "t1", "channel_only", "CNY", asOf.Add(24*time.Hour), 90, nil)
	insertAgingEntry(t, f, batchID, "t2", "channel_only", "CNY", asOf.Add(-91*24*time.Hour), 100, nil)

	rows, err := f.store.ReconAgingReport(ctx, "t1", asOf)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 7 {
		t.Fatalf("aging rows = %+v, want 7 kind/currency/bucket groups", rows)
	}
	wantCounts := map[string]int{
		AgeBucket0To7: 2, AgeBucket8To30: 3, AgeBucket31To60: 2, AgeBucket61To90: 2, AgeBucket91Plus: 1,
	}
	gotCounts := make(map[string]int)
	var totalCount int
	var totalExposure int64
	for _, row := range rows {
		gotCounts[row.Bucket] += row.Count
		totalCount += row.Count
		totalExposure += row.ExposureMinor
	}
	for bucket, want := range wantCounts {
		if gotCounts[bucket] != want {
			t.Fatalf("bucket %s count = %d, want %d; rows=%+v", bucket, gotCounts[bucket], want, rows)
		}
	}
	if totalCount != 10 || totalExposure != 1910 {
		t.Fatalf("aging totals = %d/%d, want 10/1910", totalCount, totalExposure)
	}
	other, err := f.store.ReconAgingReport(ctx, "t2", asOf)
	if err != nil || len(other) != 1 || other[0].Count != 1 || other[0].ExposureMinor != 100 {
		t.Fatalf("other tenant aging = %+v, %v", other, err)
	}
	if _, err := f.store.ReconAgingReport(ctx, "", asOf); err == nil {
		t.Fatal("empty tenant must fail")
	}
}

func TestRecoveryQueueIsReadOnlyAndOldestFirst(t *testing.T) {
	f := setupWithdrawalRecon(t)
	ctx := context.Background()
	batchID := insertAgingBatch(t, f)
	now := time.Now().UTC()
	insertAgingEntry(t, f, batchID, "t1", "channel_only", "CNY", now.Add(-72*time.Hour), 300, nil)
	insertAgingEntry(t, f, batchID, "t1", "amount_mismatch", "CNY", now.Add(-48*time.Hour), 200, nil)
	insertAgingEntry(t, f, batchID, "t1", "platform_only", "CNY", now.Add(-24*time.Hour), 100, nil)
	closed := now.Add(-96 * time.Hour)
	insertAgingEntry(t, f, batchID, "t1", "channel_only", "CNY", closed, 400, &closed)
	insertAgingEntry(t, f, batchID, "t1", "matched", "CNY", now.Add(-96*time.Hour), 500, nil)
	insertAgingEntry(t, f, batchID, "t2", "channel_only", "CNY", now.Add(-96*time.Hour), 600, nil)

	items, err := f.store.RecoveryQueue(ctx, "t1", 2)
	if err != nil || len(items) != 2 {
		t.Fatalf("queue = %+v, %v", items, err)
	}
	if items[0].MatchResult != MatchChannelOnly || items[0].ExposureMinor != 300 || items[0].AgeDays < 2 || items[0].Action == "" || items[1].MatchResult != MatchAmountMismatch {
		t.Fatalf("recovery order/content = %+v", items)
	}
	if got := queryCount(t, f.pool, `SELECT count(*) FROM recon_entries WHERE tenant_id='t1' AND closed_at IS NULL AND match_result <> 'matched'`); got != 3 {
		t.Fatalf("queue mutated open entries: %d", got)
	}
	if got := queryCount(t, f.pool, `SELECT count(*) FROM withdrawal_orders`); got != 0 {
		t.Fatalf("queue mutated withdrawals: %d", got)
	}
}

func insertAgingBatch(t *testing.T, f reconFixture) string {
	t.Helper()
	var id string
	if err := f.pool.QueryRow(context.Background(), `
		INSERT INTO recon_batches (id, tenant_id, biz_date, channel_id, type, file_name, file_hash, status)
		VALUES ('aging-batch', 't1', '2026-01-10', 'bank_cn_01', 'withdrawal', 'aging.csv', 'hash', 4)
		ON CONFLICT DO NOTHING RETURNING id`).Scan(&id); err != nil {
		var existing string
		if scanErr := f.pool.QueryRow(context.Background(), `SELECT id FROM recon_batches WHERE id='aging-batch'`).Scan(&existing); scanErr != nil {
			t.Fatal(scanErr)
		}
		id = existing
	}
	return id
}

func insertAgingEntry(t *testing.T, f reconFixture, batchID, tenantID, result, currency string, createdAt time.Time, exposure int64, closedAt *time.Time) {
	t.Helper()
	platform, channel := exposure, exposure
	if result == MatchChannelOnly {
		platform = 0
	} else if result == MatchPlatformOnly {
		channel = 0
	} else if result == MatchAmountMismatch {
		channel = exposure / 2
	}
	_, err := f.pool.Exec(context.Background(), `
		INSERT INTO recon_entries
			(tenant_id, batch_id, platform_order_id, channel_order_id, platform_amount_minor, channel_amount_minor,
			 currency, direction, match_result, created_at, closed_at)
		VALUES ($1, $2, NULL, $4, NULLIF($5, 0), NULLIF($6, 0), $7, 'out', $3, $8, $9)`,
		tenantID, batchID, result, fmt.Sprintf("aging-%d", time.Now().UnixNano()), platform, channel, currency, createdAt, closedAt)
	if err != nil {
		t.Fatal(err)
	}
}
