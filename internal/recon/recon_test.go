package recon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"bcgame/internal/deposit"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	reconDSN    = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=recon,deposit,withdraw,game,ledger"
	depositDSN  = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=deposit"
	csvHeader   = "channel_order_id,merchant_order_id,amount_minor,currency,status,occurred_at,direction"
	testBizDate = "2026-01-10"
	// Shared with internal/deposit because both packages own the deposit test schema.
	depositSchemaLockID int64 = 1410065407
)

type reconFixture struct {
	store       *Store
	pool        *pgxpool.Pool
	depositPool *pgxpool.Pool
}

func setupRecon(t testing.TB) reconFixture {
	t.Helper()
	return setupReconWithTracer(t, nil)
}

func setupReconWithTracer(t testing.TB, tracer pgx.QueryTracer) reconFixture {
	t.Helper()
	pool := mustReconPoolWithTracer(t, os.Getenv("TEST_RECON_DATABASE_URL"), reconDSN, tracer)
	depositPool := mustReconPoolWithTracer(t, os.Getenv("TEST_DEPOSIT_DATABASE_URL"), depositDSN, tracer)
	t.Cleanup(func() {
		pool.Close()
		depositPool.Close()
	})
	unlock := lockDepositSchema(t, pool)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		DROP SCHEMA IF EXISTS recon CASCADE;
		DROP SCHEMA IF EXISTS deposit CASCADE;
		DROP SCHEMA IF EXISTS public_recon CASCADE;
		DROP SCHEMA IF EXISTS public_deposit CASCADE;
		CREATE SCHEMA recon;
		CREATE SCHEMA deposit;
		CREATE SCHEMA public_recon;
		CREATE SCHEMA public_deposit;`); err != nil {
		t.Fatalf("reset recon/deposit schemas: %v", err)
	}
	for _, name := range []string{"001_init.sql", "002_diffs.sql", "003_recon_indexes.sql"} {
		runReconMigration(t, depositPool, "../../db/deposit/migrations/"+name)
	}
	runReconMigration(t, pool, "../../db/recon/migrations/001_init.sql")
	runReconMigration(t, pool, "../../db/recon/migrations/002_integrity.sql")
	runReconMigration(t, pool, "../../db/recon/migrations/003_aging_index.sql")
	if _, err := depositPool.Exec(ctx, `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
		VALUES
			('ch1', 't1', 'bank_cn_01', 'bank', 'CNY', 1, 100000000),
			('ch2', 't1', 'bank_cn_02', 'bank', 'CNY', 1, 100000000),
			('ch-t2', 't2', 'bank_cn_01', 'bank', 'CNY', 1, 100000000);`); err != nil {
		t.Fatalf("seed channels: %v", err)
	}
	t.Cleanup(func() {
		defer unlock()
		if _, err := pool.Exec(context.Background(), `
			DROP SCHEMA IF EXISTS recon CASCADE;
			DROP SCHEMA IF EXISTS deposit CASCADE;
			DROP SCHEMA IF EXISTS public_recon CASCADE;
			DROP SCHEMA IF EXISTS public_deposit CASCADE;`); err != nil {
			t.Errorf("cleanup recon/deposit schemas: %v", err)
		}
	})
	return reconFixture{store: NewStore(pool, deposit.NewStore(depositPool)), pool: pool, depositPool: depositPool}
}

func mustReconPool(t testing.TB, env, fallback string) *pgxpool.Pool {
	t.Helper()
	return mustReconPoolWithTracer(t, env, fallback, nil)
}

func mustReconPoolWithTracer(t testing.TB, env, fallback string, tracer pgx.QueryTracer) *pgxpool.Pool {
	t.Helper()
	dsn := env
	if dsn == "" {
		dsn = fallback
	}
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse postgres configuration: %v", err)
	}
	if tracer != nil {
		config.ConnConfig.Tracer = tracer
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("postgres unavailable: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		pool.Close()
		t.Fatalf("postgres unreachable: %v", err)
	}
	return pool
}

func lockDepositSchema(t testing.TB, pool *pgxpool.Pool) func() {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin schema lock: %v", err)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, depositSchemaLockID); err != nil {
		tx.Rollback(ctx)
		t.Fatalf("lock shared deposit test schema: %v", err)
	}
	return func() {
		if err := tx.Rollback(ctx); err != nil {
			t.Errorf("release deposit test schema lock: %v", err)
		}
	}
}

func runReconMigration(t testing.TB, pool *pgxpool.Pool, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read migration %s: %v", path, err)
	}
	if _, err := pool.Exec(context.Background(), string(b)); err != nil {
		t.Fatalf("apply migration %s: %v", path, err)
	}
}

type csvRow struct {
	channelOrderID string
	merchantOrder  string
	amount         int64
	currency       string
	status         string
	occurredAt     string
	direction      string
}

func makeCSV(t testing.TB, rows ...csvRow) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	if err := w.Write(strings.Split(csvHeader, ",")); err != nil {
		t.Fatalf("write header: %v", err)
	}
	for _, row := range rows {
		record := []string{row.channelOrderID, row.merchantOrder, fmt.Sprint(row.amount), row.currency, row.status, row.occurredAt, row.direction}
		if err := w.Write(record); err != nil {
			t.Fatalf("write row: %v", err)
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		t.Fatalf("flush CSV: %v", err)
	}
	return buf.Bytes()
}

func successRow(channelOrderID, merchantOrder string, amount int64) csvRow {
	return csvRow{
		channelOrderID: channelOrderID,
		merchantOrder:  merchantOrder,
		amount:         amount,
		currency:       "CNY",
		status:         "SUCCESS",
		occurredAt:     testBizDate + "T12:00:00Z",
		direction:      "in",
	}
}

func importInput(bizDate string, data []byte) ImportInput {
	return ImportInput{TenantID: "t1", ChannelID: "ch1", BizDate: bizDate, FileName: "statement.csv", CSV: data}
}

func insertOrder(t testing.TB, f reconFixture, id, tenantID, channelID string, amount int64, status int16, channelOrderID *string, paidAt, createdAt time.Time) {
	t.Helper()
	_, err := f.depositPool.Exec(context.Background(), `
		INSERT INTO deposit_orders
			(id, tenant_id, user_id, channel_id, amount_minor, currency, status,
			 channel_order_id, idempotency_key, expires_at, paid_at, created_at)
		VALUES ($1, $2, 'u1', $3, $4, 'CNY', $5, $6, $7, now() + interval '1 day', $8, $9)`,
		id, tenantID, channelID, amount, status, channelOrderID, "key-"+id, paidAt, createdAt)
	if err != nil {
		t.Fatalf("insert order %s: %v", id, err)
	}
}

func queryCount(t testing.TB, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count query: %v", err)
	}
	return n
}

func getBatch(t testing.TB, f reconFixture, batchID string) Batch {
	t.Helper()
	var batch Batch
	var finished *time.Time
	if err := f.pool.QueryRow(context.Background(), `
		SELECT id, tenant_id, biz_date::text, channel_id, type, file_name, file_hash,
		       row_count, total_minor, status, created_at, finished_at
		FROM recon_batches WHERE id = $1`, batchID).
		Scan(&batch.ID, &batch.TenantID, &batch.BizDate, &batch.ChannelID, &batch.Type,
			&batch.FileName, &batch.FileHash, &batch.RowCount, &batch.TotalMinor,
			&batch.Status, &batch.CreatedAt, &finished); err != nil {
		t.Fatalf("get batch: %v", err)
	}
	batch.FinishedAt = finished
	return batch
}

func TestImportCSVClassifiesFourWays(t *testing.T) {
	f := setupRecon(t)
	ctx := context.Background()
	day := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	previousDay := day.AddDate(0, 0, -1)
	nextDay := day.AddDate(0, 0, 1)
	matchedChannel := "ch-matched"
	insertOrder(t, f, "ord-matched", "t1", "ch1", 1000, 4, &matchedChannel, day.Add(time.Hour), previousDay)
	mismatchChannel := "ch-mismatch"
	insertOrder(t, f, "ord-mismatch", "t1", "ch1", 1000, 3, &mismatchChannel, day.Add(2*time.Hour), previousDay)
	insertOrder(t, f, "ord-platform-only", "t1", "ch1", 700, 3, nil, day.Add(3*time.Hour), day)
	if _, err := f.depositPool.Exec(ctx, `UPDATE deposit_orders SET paid_at = NULL WHERE id = 'ord-platform-only'`); err != nil {
		t.Fatalf("use created_at fallback: %v", err)
	}
	insertOrder(t, f, "ord-outside-day", "t1", "ch1", 800, 4, nil, previousDay, previousDay)
	insertOrder(t, f, "ord-next-day", "t1", "ch1", 850, 4, nil, nextDay, nextDay)
	insertOrder(t, f, "ord-pending", "t1", "ch1", 900, 1, nil, time.Time{}, day)
	insertOrder(t, f, "ord-other-tenant", "t2", "ch-t2", 600, 4, nil, day, day)

	channelOnlyRow := successRow("ch-only", "", 500)
	channelOnlyRow.status = "sUcCeSs"
	data := makeCSV(t,
		successRow("external-matched", "ord-matched", 1000), // merchant fallback, cross-day lookup
		successRow("ch-mismatch", "ord-mismatch", 900),
		channelOnlyRow,
	)
	data = bytes.Replace(data, []byte("\n"), []byte("\n\n"), 1) // blank lines are ignored
	batchID, err := f.store.ImportCSV(ctx, importInput(testBizDate, data))
	if err != nil {
		t.Fatalf("ImportCSV: %v", err)
	}
	batch := getBatch(t, f, batchID)
	wantHash := fmt.Sprintf("%x", sha256.Sum256(data))
	if batch.Status != BatchMatched || batch.Type != "deposit" || batch.RowCount != 3 || batch.TotalMinor != 2400 || batch.FileHash != wantHash || batch.FinishedAt == nil {
		t.Fatalf("batch = %+v, want matched deposit 3/2400 hash/finished", batch)
	}

	entries, err := f.store.ListEntries(ctx, "t1", EntryFilter{BatchID: batchID})
	if err != nil || len(entries) != 4 {
		t.Fatalf("entries = %+v, %v; want four classifications", entries, err)
	}
	byResult := make(map[string]Entry)
	for _, entry := range entries {
		byResult[entry.MatchResult] = entry
	}
	for _, result := range []string{MatchMatched, MatchPlatformOnly, MatchAmountMismatch, MatchChannelOnly} {
		if _, ok := byResult[result]; !ok {
			t.Fatalf("missing result %q in %+v", result, entries)
		}
	}
	matched := byResult[MatchMatched]
	if matched.PlatformOrderID == nil || *matched.PlatformOrderID != "ord-matched" || matched.ChannelOrderID == nil || *matched.ChannelOrderID != "external-matched" ||
		matched.PlatformAmountMinor == nil || *matched.PlatformAmountMinor != 1000 || matched.ChannelAmountMinor == nil || *matched.ChannelAmountMinor != 1000 || matched.Direction != "in" {
		t.Fatalf("matched entry = %+v", matched)
	}
	mismatch := byResult[MatchAmountMismatch]
	if mismatch.PlatformAmountMinor == nil || *mismatch.PlatformAmountMinor != 1000 || mismatch.ChannelAmountMinor == nil || *mismatch.ChannelAmountMinor != 900 {
		t.Fatalf("mismatch amounts = %+v", mismatch)
	}
	platformOnly := byResult[MatchPlatformOnly]
	if platformOnly.PlatformAmountMinor == nil || *platformOnly.PlatformAmountMinor != 700 || platformOnly.ChannelOrderID != nil || platformOnly.ChannelAmountMinor != nil {
		t.Fatalf("platform-only entry = %+v", platformOnly)
	}
	channelOnly := byResult[MatchChannelOnly]
	if channelOnly.PlatformOrderID != nil || channelOnly.PlatformAmountMinor != nil || channelOnly.ChannelAmountMinor == nil || *channelOnly.ChannelAmountMinor != 500 || channelOnly.DepositDiffID == nil {
		t.Fatalf("channel-only entry = %+v", channelOnly)
	}

	var typ, status int16
	var orderID, userID, platform bool
	var reason string
	var channel, diff int64
	if err := f.depositPool.QueryRow(ctx, `
		SELECT type, status, order_id IS NULL, user_id IS NULL, platform_minor IS NULL,
		       channel_minor, diff_minor, reason_code
		FROM deposit_diffs WHERE channel_order_id = 'ch-only'`).
		Scan(&typ, &status, &orderID, &userID, &platform, &channel, &diff, &reason); err != nil {
		t.Fatalf("query long-payment diff: %v", err)
	}
	if typ != deposit.DiffTypeOverpayment || status != deposit.DiffStatusPending || !orderID || !userID || !platform ||
		channel != 500 || diff != -500 || reason != "RECON_CHANNEL_ONLY" {
		t.Fatalf("long-payment diff = %d/%d/null:%t/%t/%t/%d/%d/%s", typ, status, orderID, userID, platform, channel, diff, reason)
	}
	if queryCount(t, f.depositPool, `SELECT count(*) FROM deposit_diffs`) != 1 {
		t.Fatal("only channel-only should create a deposit diff")
	}
}

func TestImportCSVNonEffectivePlatformStatusesAreChannelOnly(t *testing.T) {
	f := setupRecon(t)
	ctx := context.Background()
	day := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	statuses := []int16{1, 2, 5, 6, 7}
	rows := make([]csvRow, 0, len(statuses))
	for _, status := range statuses {
		id := fmt.Sprintf("ord-status-%d", status)
		channelOrderID := fmt.Sprintf("ch-status-%d", status)
		insertOrder(t, f, id, "t1", "ch1", 1000, status, &channelOrderID, day, day)
		rows = append(rows, successRow(channelOrderID, id, 1000))
	}

	batchID, err := f.store.ImportCSV(ctx, importInput(testBizDate, makeCSV(t, rows...)))
	if err != nil {
		t.Fatalf("ImportCSV: %v", err)
	}
	entries, err := f.store.ListEntries(ctx, "t1", EntryFilter{BatchID: batchID})
	if err != nil || len(entries) != len(statuses) {
		t.Fatalf("entries = %+v, %v; want one channel-only entry per status", entries, err)
	}
	for _, entry := range entries {
		if entry.MatchResult != MatchChannelOnly || entry.PlatformOrderID != nil || entry.PlatformAmountMinor != nil || entry.DepositDiffID == nil {
			t.Fatalf("non-effective platform order produced entry %+v, want channel_only with no platform order and a long-payment diff", entry)
		}
	}
	if got := queryCount(t, f.depositPool, `SELECT count(*) FROM deposit_diffs`); got != len(statuses) {
		t.Fatalf("long-payment diffs = %d, want %d", got, len(statuses))
	}
}

func TestImportCSVCurrencyMismatchIsAmountMismatch(t *testing.T) {
	f := setupRecon(t)
	ctx := context.Background()
	day := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	channelOrderID := "ch-usd"
	insertOrder(t, f, "ord-cny", "t1", "ch1", 1000, 4, &channelOrderID, day, day)
	row := successRow(channelOrderID, "ord-cny", 1000)
	row.currency = "USD"

	batchID, err := f.store.ImportCSV(ctx, importInput(testBizDate, makeCSV(t, row)))
	if err != nil {
		t.Fatalf("ImportCSV: %v", err)
	}
	entries, err := f.store.ListEntries(ctx, "t1", EntryFilter{BatchID: batchID})
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries = %+v, %v; want one amount mismatch", entries, err)
	}
	entry := entries[0]
	if entry.MatchResult != MatchAmountMismatch || entry.PlatformOrderID == nil || *entry.PlatformOrderID != "ord-cny" ||
		entry.PlatformAmountMinor == nil || *entry.PlatformAmountMinor != 1000 ||
		entry.ChannelAmountMinor == nil || *entry.ChannelAmountMinor != 1000 || entry.Currency != "USD" {
		t.Fatalf("currency mismatch entry = %+v, want amount_mismatch preserving the channel currency", entry)
	}
	if got := queryCount(t, f.depositPool, `SELECT count(*) FROM deposit_diffs`); got != 0 {
		t.Fatalf("deposit diffs = %d, want 0", got)
	}
}

func TestImportCSVRejectsChannelRowsOutsideUTCDate(t *testing.T) {
	for _, tc := range []struct {
		name       string
		occurredAt string
	}{
		{name: "previous UTC date", occurredAt: "2026-01-09T23:59:59Z"},
		{name: "next UTC date", occurredAt: "2026-01-11T00:00:00Z"},
		{name: "local date differs from UTC date", occurredAt: "2026-01-10T23:00:00-05:00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupRecon(t)
			valid := successRow("valid-before-invalid", "", 100)
			invalid := successRow("invalid-date", "", 200)
			invalid.occurredAt = tc.occurredAt
			if _, err := f.store.ImportCSV(context.Background(), importInput(testBizDate, makeCSV(t, valid, invalid))); err == nil {
				t.Fatal("channel row outside the batch UTC date must fail the entire import")
			}
			assertReconCounts(t, f, 0, 0, 0)
		})
	}
}

func TestImportCSVAcceptsChannelRowByUTCDate(t *testing.T) {
	f := setupRecon(t)
	row := successRow("utc-date", "", 100)
	row.occurredAt = "2026-01-09T19:00:00-05:00" // 2026-01-10T00:00:00Z
	batchID, err := f.store.ImportCSV(context.Background(), importInput(testBizDate, makeCSV(t, row)))
	if err != nil {
		t.Fatalf("ImportCSV: %v", err)
	}
	entries, err := f.store.ListEntries(context.Background(), "t1", EntryFilter{BatchID: batchID})
	if err != nil || len(entries) != 1 || entries[0].MatchResult != MatchChannelOnly {
		t.Fatalf("entries = %+v, %v; want accepted UTC-date channel row", entries, err)
	}
}

func TestImportCSVIdempotentByHash(t *testing.T) {
	f := setupRecon(t)
	ctx := context.Background()
	data := makeCSV(t, successRow("ch-only", "", 500))
	first, err := f.store.ImportCSV(ctx, importInput(testBizDate, data))
	if err != nil {
		t.Fatalf("first import: %v", err)
	}
	second, err := f.store.ImportCSV(ctx, importInput(testBizDate, data))
	if err != nil || second != first {
		t.Fatalf("second import = %q, %v; want %q", second, err, first)
	}
	assertReconCounts(t, f, 1, 1, 1)
	changed := makeCSV(t, successRow("ch-only", "", 501))
	if _, err := f.store.ImportCSV(ctx, importInput(testBizDate, changed)); err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("changed hash import error = %v, want conflict", err)
	}
	assertReconCounts(t, f, 1, 1, 1)
}

func assertReconCounts(t *testing.T, f reconFixture, batches, entries, diffs int) {
	t.Helper()
	if got := queryCount(t, f.pool, `SELECT count(*) FROM recon_batches`); got != batches {
		t.Fatalf("batches = %d, want %d", got, batches)
	}
	if got := queryCount(t, f.pool, `SELECT count(*) FROM recon_entries`); got != entries {
		t.Fatalf("entries = %d, want %d", got, entries)
	}
	if got := queryCount(t, f.depositPool, `SELECT count(*) FROM deposit_diffs`); got != diffs {
		t.Fatalf("diffs = %d, want %d", got, diffs)
	}
}

func TestImportCSVRejectsDuplicateOrAmbiguousRefs(t *testing.T) {
	t.Run("duplicate channel order", func(t *testing.T) {
		f := setupRecon(t)
		data := makeCSV(t, successRow("duplicate", "", 100), successRow("duplicate", "", 200))
		if _, err := f.store.ImportCSV(context.Background(), importInput(testBizDate, data)); err == nil {
			t.Fatal("duplicate channel_order_id must fail")
		}
		assertReconCounts(t, f, 0, 0, 0)
	})

	t.Run("one channel matches multiple platform orders", func(t *testing.T) {
		f := setupRecon(t)
		channel := "duplicate"
		insertOrder(t, f, "ord-a", "t1", "ch1", 100, 4, &channel, time.Now(), time.Now())
		insertOrder(t, f, "ord-b", "t1", "ch1", 100, 4, &channel, time.Now(), time.Now())
		data := makeCSV(t, successRow("prior-channel-only", "", 50), successRow("duplicate", "", 100))
		if _, err := f.store.ImportCSV(context.Background(), importInput(testBizDate, data)); err == nil {
			t.Fatal("ambiguous channel reference must fail")
		}
		assertReconCounts(t, f, 0, 0, 0)
	})

	t.Run("merchant points to another order", func(t *testing.T) {
		f := setupRecon(t)
		channelA, channelB := "ch-a", "ch-b"
		insertOrder(t, f, "ord-a", "t1", "ch1", 100, 4, &channelA, time.Now(), time.Now())
		insertOrder(t, f, "ord-b", "t1", "ch1", 100, 4, &channelB, time.Now(), time.Now())
		data := makeCSV(t, successRow("prior-channel-only", "", 50), successRow("ch-a", "ord-b", 100))
		if _, err := f.store.ImportCSV(context.Background(), importInput(testBizDate, data)); err == nil {
			t.Fatal("conflicting channel and merchant references must fail")
		}
		assertReconCounts(t, f, 0, 0, 0)
	})
}

func TestImportCSVRejectsInvalidInputBeforeWriting(t *testing.T) {
	valid := string(makeCSV(t, successRow("ch-1", "", 100)))
	cases := map[string][]byte{
		"missing column":    []byte(strings.Replace(valid, ",SUCCESS,", ",", 1)),
		"extra column":      []byte(strings.Replace(valid, ",in\n", ",in,extra\n", 1)),
		"unknown header":    []byte(strings.Replace(valid, "merchant_order_id", "unknown", 1)),
		"empty channel":     []byte(strings.Replace(valid, "ch-1,", ",", 1)),
		"zero amount":       []byte(strings.Replace(valid, ",100,", ",0,", 1)),
		"negative amount":   []byte(strings.Replace(valid, ",100,", ",-1,", 1)),
		"empty currency":    []byte(strings.Replace(valid, ",CNY,", ",,", 1)),
		"failed status":     []byte(strings.Replace(valid, "SUCCESS", "FAILED", 1)),
		"bad timestamp":     []byte(strings.Replace(valid, testBizDate+"T12:00:00Z", "yesterday", 1)),
		"out direction":     []byte(strings.Replace(valid, ",in\n", ",out\n", 1)),
		"invalid UTF8":      append([]byte(valid[:len(valid)-1]), 0xff),
		"oversize":          []byte(valid + strings.Repeat(" ", (1<<20)+1)),
		"duplicate channel": makeCSV(t, successRow("dup", "", 1), successRow("dup", "", 2)),
		"empty file":        {},
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			f := setupRecon(t)
			if _, err := f.store.ImportCSV(context.Background(), importInput(testBizDate, data)); err == nil {
				t.Fatal("invalid CSV must fail")
			}
			assertReconCounts(t, f, 0, 0, 0)
		})
	}
}

func TestCloseEntryClosesLinkedDiff(t *testing.T) {
	f := setupRecon(t)
	ctx := context.Background()
	batchID, err := f.store.ImportCSV(ctx, importInput(testBizDate, makeCSV(t, successRow("ch-only", "", 500))))
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	entries, err := f.store.ListEntries(ctx, "t1", EntryFilter{BatchID: batchID, MatchResult: MatchChannelOnly})
	if err != nil || len(entries) != 1 {
		t.Fatalf("channel-only entries = %+v, %v", entries, err)
	}
	entry := entries[0]
	if entry.DepositDiffID == nil {
		t.Fatal("channel-only entry must link a diff")
	}
	if err := f.store.CloseEntry(ctx, "t1", entry.ID, "operator-1", "channel confirmed refund"); err != nil {
		t.Fatalf("CloseEntry: %v", err)
	}
	closed, err := f.store.ListEntries(ctx, "t1", EntryFilter{BatchID: batchID})
	if err != nil || len(closed) != 1 {
		t.Fatalf("closed entries = %+v, %v", closed, err)
	}
	if closed[0].ClosedAt == nil || closed[0].ClosedBy == nil || *closed[0].ClosedBy != "operator-1" || closed[0].Resolution == nil || *closed[0].Resolution != "channel confirmed refund" {
		t.Fatalf("entry closure = %+v", closed[0])
	}
	var diffStatus int16
	var approvedBy, resolution string
	var resolvedAt *time.Time
	if err := f.depositPool.QueryRow(ctx, `SELECT status, approved_by, resolution, resolved_at FROM deposit_diffs WHERE id = $1`, *entry.DepositDiffID).
		Scan(&diffStatus, &approvedBy, &resolution, &resolvedAt); err != nil {
		t.Fatalf("query linked diff: %v", err)
	}
	if diffStatus != deposit.DiffStatusClosed || approvedBy != "operator-1" || resolution != "channel confirmed refund" || resolvedAt == nil {
		t.Fatalf("linked diff = %d/%q/%q/%v", diffStatus, approvedBy, resolution, resolvedAt)
	}
	if err := f.store.CloseEntry(ctx, "t1", entry.ID, "operator-2", "again"); err == nil {
		t.Fatal("repeated CloseEntry must fail")
	}
}

func TestCloseEntryRollsBackDiffClosureWhenEntryUpdateFails(t *testing.T) {
	f := setupRecon(t)
	ctx := context.Background()
	batchID, err := f.store.ImportCSV(ctx, importInput(testBizDate, makeCSV(t, successRow("ch-only", "", 500))))
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	entries, err := f.store.ListEntries(ctx, "t1", EntryFilter{BatchID: batchID})
	if err != nil || len(entries) != 1 || entries[0].DepositDiffID == nil {
		t.Fatalf("entries = %+v, %v; want one channel-only entry linked to a diff", entries, err)
	}
	if _, err := f.pool.Exec(ctx, `
		CREATE FUNCTION recon.reject_entry_update() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			RAISE EXCEPTION 'forced recon entry update failure';
		END;
		$$;
		CREATE TRIGGER reject_entry_update BEFORE UPDATE ON recon.recon_entries
		FOR EACH ROW EXECUTE FUNCTION recon.reject_entry_update();`); err != nil {
		t.Fatalf("install failing update trigger: %v", err)
	}

	if err := f.store.CloseEntry(ctx, "t1", entries[0].ID, "operator", "done"); err == nil {
		t.Fatal("forced recon entry update failure must fail closure")
	}
	var status int16
	var approvedBy, resolution *string
	var resolvedAt *time.Time
	if err := f.depositPool.QueryRow(ctx, `
		SELECT status, approved_by, resolution, resolved_at FROM deposit_diffs WHERE id = $1`, *entries[0].DepositDiffID).
		Scan(&status, &approvedBy, &resolution, &resolvedAt); err != nil {
		t.Fatalf("query linked diff after rollback: %v", err)
	}
	if status != deposit.DiffStatusPending || approvedBy != nil || resolution != nil || resolvedAt != nil {
		t.Fatalf("linked diff closure did not roll back: status=%d approved_by=%v resolution=%v resolved_at=%v", status, approvedBy, resolution, resolvedAt)
	}
	var closedAt *time.Time
	if err := f.pool.QueryRow(ctx, `SELECT closed_at FROM recon_entries WHERE id = $1`, entries[0].ID).Scan(&closedAt); err != nil {
		t.Fatalf("query entry: %v", err)
	}
	if closedAt != nil {
		t.Fatalf("entry must remain open after rollback, got %v", closedAt)
	}
}

func TestCloseEntryRejectsMatchedAndMissingFields(t *testing.T) {
	f := setupRecon(t)
	ctx := context.Background()
	channel := "ch-matched"
	day := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	insertOrder(t, f, "ord-matched", "t1", "ch1", 100, 4, &channel, day, day)
	batchID, err := f.store.ImportCSV(ctx, importInput(testBizDate, makeCSV(t, successRow(channel, "ord-matched", 100))))
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	entries, err := f.store.ListEntries(ctx, "t1", EntryFilter{BatchID: batchID})
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries = %+v, %v", entries, err)
	}
	if err := f.store.CloseEntry(ctx, "t1", entries[0].ID, "operator", "done"); err == nil {
		t.Fatal("matched entry must not be closable")
	}
	if err := f.store.CloseEntry(ctx, "t1", entries[0].ID, "", "done"); err == nil {
		t.Fatal("empty operator must fail")
	}
	if err := f.store.CloseEntry(ctx, "t1", entries[0].ID, "operator", " "); err == nil {
		t.Fatal("blank resolution must fail")
	}
	if err := f.store.CloseEntry(ctx, "t2", entries[0].ID, "operator", "done"); err == nil {
		t.Fatal("other tenant must fail")
	}
}

func TestListEntriesFilters(t *testing.T) {
	f := setupRecon(t)
	ctx := context.Background()
	day := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	channel := "ch-matched"
	insertOrder(t, f, "ord-matched", "t1", "ch1", 100, 4, &channel, day, day)
	insertOrder(t, f, "ord-mismatch", "t1", "ch1", 200, 4, nil, day, day)
	insertOrder(t, f, "ord-platform", "t1", "ch1", 300, 4, nil, day, day)
	batch1, err := f.store.ImportCSV(ctx, importInput(testBizDate, makeCSV(t,
		successRow(channel, "ord-matched", 100),
		successRow("ch-mismatch", "ord-mismatch", 199),
		successRow("ch-only", "", 50),
	)))
	if err != nil {
		t.Fatalf("first import: %v", err)
	}
	secondDayRow := successRow("ch-only-2", "", 60)
	secondDayRow.occurredAt = "2026-01-11T12:00:00Z"
	batch2, err := f.store.ImportCSV(ctx, importInput("2026-01-11", makeCSV(t, secondDayRow)))
	if err != nil {
		t.Fatalf("second import: %v", err)
	}

	for _, tc := range []struct {
		name   string
		filter EntryFilter
		want   int
	}{
		{name: "batch and result", filter: EntryFilter{BatchID: batch1, MatchResult: MatchAmountMismatch}, want: 1},
		{name: "result only", filter: EntryFilter{MatchResult: MatchPlatformOnly}, want: 1},
		{name: "second batch", filter: EntryFilter{BatchID: batch2}, want: 1},
		{name: "unknown result", filter: EntryFilter{MatchResult: "unknown"}, want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entries, err := f.store.ListEntries(ctx, "t1", tc.filter)
			if err != nil || len(entries) != tc.want {
				t.Fatalf("ListEntries = %d, %v; want %d", len(entries), err, tc.want)
			}
		})
	}
	otherTenant, err := f.store.ListEntries(ctx, "t2", EntryFilter{})
	if err != nil || len(otherTenant) != 0 {
		t.Fatalf("other tenant entries = %+v, %v", otherTenant, err)
	}

	for i := 0; i < 100; i++ {
		if _, err := f.pool.Exec(ctx, `
			INSERT INTO recon_entries
				(tenant_id, batch_id, platform_order_id, platform_amount_minor, currency, direction, match_result)
			VALUES ('t1', $1, $2, 1, 'CNY', 'in', 'matched')`, batch1, fmt.Sprintf("extra-%d", i)); err != nil {
			t.Fatalf("seed extra entry: %v", err)
		}
	}
	entries, err := f.store.ListEntries(ctx, "t1", EntryFilter{})
	if err != nil || len(entries) != 100 {
		t.Fatalf("default limit entries = %d, %v; want 100", len(entries), err)
	}
	limited, err := f.store.ListEntries(ctx, "t1", EntryFilter{MatchResult: MatchMatched, Limit: 2})
	if err != nil || len(limited) != 2 {
		t.Fatalf("limited entries = %d, %v; want 2", len(limited), err)
	}
}
