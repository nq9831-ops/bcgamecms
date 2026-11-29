package recon

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"testing"
	"time"
)

func TestImportWithdrawalCSVClassifiesFourWays(t *testing.T) {
	f := setupWithdrawalRecon(t)
	ctx := context.Background()
	day := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	seedWithdrawal(t, f, "wd-matched", "t1", "bank_cn_01", 1000, 4, "channel-matched", day)
	seedWithdrawal(t, f, "wd-mismatch", "t1", "bank_cn_01", 1000, 3, "channel-mismatch", day)
	seedWithdrawal(t, f, "wd-platform", "t1", "bank_cn_01", 700, 4, "", day)
	seedWithdrawal(t, f, "wd-pending", "t1", "bank_cn_01", 900, 1, "channel-pending", day)
	seedWithdrawal(t, f, "wd-other-tenant", "t2", "bank_cn_01", 600, 4, "channel-other", day)

	batchID, err := f.store.ImportWithdrawalCSV(ctx, ImportInput{
		TenantID: "t1", ChannelID: "bank_cn_01", BizDate: testBizDate, FileName: "withdrawals.csv",
		CSV: makeWithdrawalCSV(t,
			withdrawalCSVRow{ChannelOrderID: "external-matched", OrderID: "wd-matched", Amount: 1000},
			withdrawalCSVRow{ChannelOrderID: "channel-mismatch", Amount: 900},
			withdrawalCSVRow{ChannelOrderID: "channel-only", Amount: 500},
			withdrawalCSVRow{ChannelOrderID: "channel-pending", OrderID: "wd-pending", Amount: 900},
			withdrawalCSVRow{ChannelOrderID: "channel-other", OrderID: "wd-other-tenant", Amount: 600},
		),
	})
	if err != nil {
		t.Fatalf("ImportWithdrawalCSV: %v", err)
	}
	batch := getBatch(t, f, batchID)
	if batch.Type != "withdrawal" || batch.Status != BatchMatched || batch.RowCount != 5 || batch.TotalMinor != 3900 || batch.FinishedAt == nil {
		t.Fatalf("withdrawal batch = %+v", batch)
	}
	entries, err := f.store.ListEntries(ctx, "t1", EntryFilter{BatchID: batchID})
	if err != nil || len(entries) != 6 {
		t.Fatalf("entries = %+v, %v; want six entries", entries, err)
	}
	byResult := make(map[string]Entry)
	for _, entry := range entries {
		byResult[entry.MatchResult] = entry
		if entry.Direction != "out" || entry.DepositDiffID != nil {
			t.Fatalf("withdrawal entry must be outbound without deposit diff: %+v", entry)
		}
	}
	for _, result := range []string{MatchMatched, MatchPlatformOnly, MatchAmountMismatch, MatchChannelOnly} {
		if _, ok := byResult[result]; !ok {
			t.Fatalf("missing %s in %+v", result, entries)
		}
	}
	if got := *byResult[MatchMatched].PlatformOrderID; got != "wd-matched" {
		t.Fatalf("matched withdrawal = %q", got)
	}
	if got := *byResult[MatchPlatformOnly].PlatformOrderID; got != "wd-platform" {
		t.Fatalf("platform-only withdrawal = %q", got)
	}
	if got := queryCount(t, f.depositPool, `SELECT count(*) FROM deposit_diffs`); got != 0 {
		t.Fatalf("withdrawal reconciliation wrote %d deposit diffs", got)
	}
}

func TestImportWithdrawalCSVCurrencyAndUTCValidation(t *testing.T) {
	t.Run("currency mismatch", func(t *testing.T) {
		f := setupWithdrawalRecon(t)
		seedWithdrawal(t, f, "wd-cny", "t1", "bank_cn_01", 1000, 4, "channel-cny", time.Now())
		row := withdrawalCSVRow{ChannelOrderID: "channel-cny", Amount: 1000, Currency: "USD"}
		batchID, err := f.store.ImportWithdrawalCSV(context.Background(), ImportInput{TenantID: "t1", ChannelID: "bank_cn_01", BizDate: testBizDate, FileName: "w.csv", CSV: makeWithdrawalCSV(t, row)})
		if err != nil {
			t.Fatal(err)
		}
		entries, err := f.store.ListEntries(context.Background(), "t1", EntryFilter{BatchID: batchID})
		if err != nil || len(entries) != 1 || entries[0].MatchResult != MatchAmountMismatch || entries[0].Currency != "USD" {
			t.Fatalf("entries = %+v, %v", entries, err)
		}
	})
	t.Run("invalid input rolls back", func(t *testing.T) {
		f := setupWithdrawalRecon(t)
		rows := []withdrawalCSVRow{
			{ChannelOrderID: "valid", Amount: 100},
			{ChannelOrderID: "invalid", Amount: 100, OccurredAt: "2026-01-09T23:59:59Z"},
		}
		_, err := f.store.ImportWithdrawalCSV(context.Background(), ImportInput{TenantID: "t1", ChannelID: "bank_cn_01", BizDate: testBizDate, FileName: "w.csv", CSV: makeWithdrawalCSV(t, rows...)})
		if err == nil {
			t.Fatal("non-UTC business date must fail")
		}
		assertReconCounts(t, f, 0, 0, 0)
	})
}

func TestImportWithdrawalCSVIdempotentAndTenantScoped(t *testing.T) {
	f := setupWithdrawalRecon(t)
	ctx := context.Background()
	data := makeWithdrawalCSV(t, withdrawalCSVRow{ChannelOrderID: "channel-only", Amount: 500})
	in := ImportInput{TenantID: "t1", ChannelID: "bank_cn_01", BizDate: testBizDate, FileName: "w.csv", CSV: data}
	first, err := f.store.ImportWithdrawalCSV(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.store.ImportWithdrawalCSV(ctx, in)
	if err != nil || first != second {
		t.Fatalf("duplicate import = %q, %v; want %q", second, err, first)
	}
	assertReconCounts(t, f, 1, 1, 0)
	other, err := f.store.ImportWithdrawalCSV(ctx, ImportInput{TenantID: "t2", ChannelID: "bank_cn_01", BizDate: testBizDate, FileName: "w.csv", CSV: data})
	if err != nil || other == first {
		t.Fatalf("other tenant import = %q, %v", other, err)
	}
	entries, err := f.store.ListEntries(ctx, "t2", EntryFilter{BatchID: other})
	if err != nil || len(entries) != 1 || entries[0].TenantID != "t2" {
		t.Fatalf("other tenant entries = %+v, %v", entries, err)
	}
}

type withdrawalCSVRow struct {
	ChannelOrderID string
	OrderID        string
	Amount         int64
	Currency       string
	Status         string
	OccurredAt     string
}

func makeWithdrawalCSV(t *testing.T, rows ...withdrawalCSVRow) []byte {
	t.Helper()
	var body bytes.Buffer
	writer := csv.NewWriter(&body)
	if err := writer.Write([]string{"channel_order_id", "order_id", "amount", "currency", "status", "occurred_at"}); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		currency, status, occurred := row.Currency, row.Status, row.OccurredAt
		if currency == "" {
			currency = "CNY"
		}
		if status == "" {
			status = "SUCCESS"
		}
		if occurred == "" {
			occurred = testBizDate + "T12:00:00Z"
		}
		if err := writer.Write([]string{row.ChannelOrderID, row.OrderID, fmt.Sprint(row.Amount), currency, status, occurred}); err != nil {
			t.Fatal(err)
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		t.Fatal(err)
	}
	return body.Bytes()
}

func setupWithdrawalRecon(t *testing.T) reconFixture {
	t.Helper()
	f := setupRecon(t)
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `DROP SCHEMA IF EXISTS withdraw CASCADE; CREATE SCHEMA withdraw;`); err != nil {
		t.Fatal(err)
	}
	runReconMigration(t, f.pool, "../../db/withdraw/migrations/001_init.sql")
	runReconMigration(t, f.pool, "../../db/withdraw/migrations/006_recon_indexes.sql")
	t.Cleanup(func() {
		if _, err := f.pool.Exec(context.Background(), `DROP SCHEMA IF EXISTS withdraw CASCADE;`); err != nil {
			t.Errorf("cleanup withdrawal schema: %v", err)
		}
	})
	return f
}

func seedWithdrawal(t *testing.T, f reconFixture, id, tenantID, channel string, amount int64, status int16, payoutRef string, paidAt time.Time) {
	t.Helper()
	_, err := f.pool.Exec(context.Background(), `
		INSERT INTO payee_accounts (id, tenant_id, user_id, name_hash, account_no_hash, verified)
		VALUES ($1 || '-payee', $1, 'u1', '\x00', '\x01', true)
		ON CONFLICT DO NOTHING`, tenantID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.pool.Exec(context.Background(), `
		INSERT INTO withdrawal_orders
			(id, tenant_id, user_id, payee_id, amount_minor, currency, status, idempotency_key, payout_channel, payout_ref, paid_at)
		VALUES ($1, $2, 'u1', $2 || '-payee', $3, 'CNY', $4, $1, $5, NULLIF($6, ''), $7)`,
		id, tenantID, amount, status, channel, payoutRef, paidAt)
	if err != nil {
		t.Fatal(err)
	}
}
