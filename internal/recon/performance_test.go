package recon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type recordedQuery struct {
	sql  string
	args []any
}

type recordingTracer struct {
	mu      sync.Mutex
	queries []recordedQuery
}

func (r *recordingTracer) TraceQueryStart(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	r.queries = append(r.queries, recordedQuery{sql: data.SQL, args: append([]any(nil), data.Args...)})
	r.mu.Unlock()
	return context.Background()
}

func (r *recordingTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *recordingTracer) reset() {
	r.mu.Lock()
	r.queries = nil
	r.mu.Unlock()
}

func (r *recordingTracer) snapshot() []recordedQuery {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recordedQuery(nil), r.queries...)
}

func TestImportCSVBatchesDatabaseRoundTrips(t *testing.T) {
	tracer := &recordingTracer{}
	f := setupReconWithTracer(t, tracer)
	ctx := context.Background()
	const rows = 1000
	if _, err := f.depositPool.Exec(ctx, `
		INSERT INTO deposit_orders
			(id, tenant_id, user_id, channel_id, amount_minor, currency, status,
			 channel_order_id, idempotency_key, expires_at, paid_at, created_at)
		SELECT 'ord-' || n, 't1', 'u1', 'ch1', 100, 'CNY', 4,
		       'ch-' || n, 'key-' || n, now() + interval '1 day', now(), now()
		FROM generate_series(1, $1::int) AS n`, rows); err != nil {
		t.Fatal(err)
	}
	csvRows := make([]csvRow, 0, rows)
	for i := 1; i <= rows; i++ {
		csvRows = append(csvRows, successRow(fmt.Sprintf("ch-%d", i), fmt.Sprintf("ord-%d", i), 100))
	}

	tracer.reset()
	batchID, err := f.store.ImportCSV(ctx, importInput(testBizDate, makeCSV(t, csvRows...)))
	if err != nil {
		t.Fatal(err)
	}
	queryCount := len(tracer.snapshot())
	t.Logf("ImportCSV SQL round trips for %d matched rows: %d", rows, queryCount)
	if queryCount > 20 {
		t.Fatalf("ImportCSV issued %d SQL round trips for %d matched rows, want batched <= 20", queryCount, rows)
	}
	entries, err := f.store.ListEntries(ctx, "t1", EntryFilter{BatchID: batchID, Limit: rows + 1})
	if err != nil || len(entries) != rows {
		t.Fatalf("entries=%d err=%v, want %d", len(entries), err, rows)
	}
	for _, entry := range entries {
		if entry.MatchResult != MatchMatched || entry.PlatformOrderID == nil || entry.ChannelOrderID == nil {
			t.Fatalf("unexpected batched entry: %+v", entry)
		}
	}
}

func TestImportWithdrawalCSVBatchesDatabaseRoundTrips(t *testing.T) {
	tracer := &recordingTracer{}
	f := setupReconWithTracer(t, tracer)
	if _, err := f.pool.Exec(context.Background(), `DROP SCHEMA IF EXISTS withdraw CASCADE; CREATE SCHEMA withdraw;`); err != nil {
		t.Fatal(err)
	}
	runReconMigration(t, f.pool, "../../db/withdraw/migrations/001_init.sql")
	runReconMigration(t, f.pool, "../../db/withdraw/migrations/003_recon_indexes.sql")
	t.Cleanup(func() {
		if _, err := f.pool.Exec(context.Background(), `DROP SCHEMA IF EXISTS withdraw CASCADE`); err != nil {
			t.Errorf("cleanup withdrawal schema: %v", err)
		}
	})
	ctx := context.Background()
	const rows = 1000
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO payee_accounts (id, tenant_id, user_id, name_hash, account_no_hash, verified)
		VALUES ('payee', 't1', 'u1', '\x00', '\x01', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO withdrawal_orders
			(id, tenant_id, user_id, payee_id, amount_minor, currency, status,
			 idempotency_key, payout_channel, payout_ref, paid_at)
		SELECT 'wd-' || n, 't1', 'u1', 'payee', 100, 'CNY', 4,
		       'key-' || n, 'bank_cn_01', 'wch-' || n, now()
		FROM generate_series(1, $1::int) AS n`, rows); err != nil {
		t.Fatal(err)
	}
	csvRows := make([]withdrawalCSVRow, 0, rows)
	for i := 1; i <= rows; i++ {
		csvRows = append(csvRows, withdrawalCSVRow{
			ChannelOrderID: fmt.Sprintf("wch-%d", i), OrderID: fmt.Sprintf("wd-%d", i), Amount: 100,
		})
	}

	tracer.reset()
	batchID, err := f.store.ImportWithdrawalCSV(ctx, ImportInput{
		TenantID: "t1", ChannelID: "bank_cn_01", BizDate: testBizDate,
		FileName: "withdrawals.csv", CSV: makeWithdrawalCSV(t, csvRows...),
	})
	if err != nil {
		t.Fatal(err)
	}
	queryCount := len(tracer.snapshot())
	t.Logf("ImportWithdrawalCSV SQL round trips for %d matched rows: %d", rows, queryCount)
	if queryCount > 20 {
		t.Fatalf("ImportWithdrawalCSV issued %d SQL round trips for %d matched rows, want batched <= 20", queryCount, rows)
	}
	entries, err := f.store.ListEntries(ctx, "t1", EntryFilter{BatchID: batchID, Limit: rows + 1})
	if err != nil || len(entries) != rows {
		t.Fatalf("entries=%d err=%v, want %d", len(entries), err, rows)
	}
	for _, entry := range entries {
		if entry.MatchResult != MatchMatched || entry.Direction != "out" {
			t.Fatalf("unexpected batched withdrawal entry: %+v", entry)
		}
	}
}

func TestCheckIntegrityBatchesFindingPersistence(t *testing.T) {
	tracer := &recordingTracer{}
	f := setupIntegrityWithTracer(t, tracer)
	ctx := context.Background()
	seedBalancedAccount(t, f)
	asOf := time.Now().UTC()
	const findings = 1000
	if _, err := f.depositPool.Exec(ctx, `
		INSERT INTO deposit_orders
			(id, tenant_id, user_id, channel_id, amount_minor, currency, status,
			 idempotency_key, expires_at, paid_at, credited_at, created_at)
		SELECT 'missing-' || n, 't1', 'u1', 'ch1', 100, 'CNY', 4,
		       'missing-key-' || n, $1::timestamptz + interval '1 day', $1, $1, $1
		FROM generate_series(1, $2::int) AS n`, asOf.Add(-time.Minute), findings); err != nil {
		t.Fatal(err)
	}

	tracer.reset()
	report, err := f.store.CheckIntegrity(ctx, "t1", asOf)
	if err != nil {
		t.Fatal(err)
	}
	if report.Mismatches != findings {
		t.Fatalf("mismatches=%d, want %d", report.Mismatches, findings)
	}
	queryCount := len(tracer.snapshot())
	t.Logf("CheckIntegrity SQL round trips for %d findings: %d", findings, queryCount)
	if queryCount > 20 {
		t.Fatalf("CheckIntegrity issued %d SQL round trips for %d findings, want batched <= 20", queryCount, findings)
	}
}

func TestCheckIntegrityUsesTenantCutoffIndexes(t *testing.T) {
	tracer := &recordingTracer{}
	f := setupIntegrityWithTracer(t, tracer)
	ctx := context.Background()
	seedBalancedAccount(t, f)
	asOf := time.Now().UTC()
	if _, err := f.depositPool.Exec(ctx, `
		INSERT INTO deposit_orders
			(id, tenant_id, user_id, channel_id, amount_minor, currency, status,
			 idempotency_key, expires_at, paid_at, credited_at, created_at)
		SELECT 'noise-d-' || n, 't2', 'u2', 'ch-t2', 100, 'CNY', 4,
		       'noise-key-d-' || n, $1::timestamptz + interval '1 day', $1, $1, $1
		FROM generate_series(1, 10000) AS n`, asOf.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.withdrawPool.Exec(ctx, `
		INSERT INTO payee_accounts (id, tenant_id, user_id, name_hash, account_no_hash, verified)
		VALUES ('noise-payee', 't2', 'u2', '\x00', '\x01', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.withdrawPool.Exec(ctx, `
		INSERT INTO withdrawal_orders
			(id, tenant_id, user_id, payee_id, amount_minor, currency, status,
			 idempotency_key, paid_at, created_at)
		SELECT 'noise-w-' || n, 't2', 'u2', 'noise-payee', 100, 'CNY', 5,
		       'noise-key-w-' || n, $1, $1
		FROM generate_series(1, 10000) AS n`, asOf.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.gamePool.Exec(ctx, `
		INSERT INTO bets
			(id, tenant_id, user_id, round_id, game_id, table_id, currency,
			 total_stake_minor, odds_snapshot, status, placed_at, settled_at)
		SELECT 'noise-b-' || n, 't2', 'u2', 'round-1', 'dice', 'table-1', 'CNY',
		       100, '{}', 4, $1, $1
		FROM generate_series(1, 10000) AS n`, asOf.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	seedDepositWithoutJournal(t, f, "d-missing", "t1", 4, asOf.Add(-time.Minute))
	seedWithdrawalWithoutJournal(t, f, "w-missing", "t1", 5, asOf.Add(-time.Minute))
	seedBetWithoutJournal(t, f, "b-missing", "t1", 4, asOf.Add(-time.Minute))

	tracer.reset()
	report, err := f.store.CheckIntegrity(ctx, "t1", asOf)
	if err != nil {
		t.Fatal(err)
	}
	if report.OrdersChecked != 3 || report.Mismatches != 3 {
		t.Fatalf("report=%+v, want only t1's three orders", report)
	}

	wantIndexes := map[string]string{
		"FROM deposit_orders o":    "idx_deposit_integrity_effective",
		"FROM withdrawal_orders o": "idx_withdraw_integrity_effective",
		"FROM bets o":              "idx_bet_integrity_effective",
	}
	for _, query := range tracer.snapshot() {
		for fragment, wantIndex := range wantIndexes {
			if !strings.Contains(query.sql, fragment) {
				continue
			}
			plan := explainPlan(t, f.pool, query)
			if !strings.Contains(plan, wantIndex) {
				t.Fatalf("query %s plan=%s, want index %s", fragment, plan, wantIndex)
			}
			delete(wantIndexes, fragment)
		}
	}
	if len(wantIndexes) != 0 {
		t.Fatalf("missing captured integrity queries: %v", wantIndexes)
	}
}

func explainPlan(t testing.TB, pool *pgxpool.Pool, query recordedQuery) string {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, `EXPLAIN (FORMAT JSON) `+query.sql, query.args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var raw []byte
	if !rows.Next() {
		t.Fatalf("EXPLAIN returned no plan: %v", rows.Err())
	}
	if err := rows.Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var decoded []struct {
		Plan json.RawMessage `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 1 {
		t.Fatalf("unexpected EXPLAIN payload: %s", raw)
	}
	return string(decoded[0].Plan)
}

func BenchmarkCheckIntegrityScale(b *testing.B) {
	for _, accounts := range []int{1000, 10000} {
		b.Run(fmt.Sprintf("accounts=%d", accounts), func(b *testing.B) {
			f := setupIntegrity(b)
			ctx := context.Background()
			if _, err := f.ledgerPool.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1', 'bench', 'CNY')`); err != nil {
				b.Fatal(err)
			}
			if _, err := f.ledgerPool.Exec(ctx, `
				INSERT INTO ledger_accounts
					(tenant_id, owner_type, user_id, currency, kind, subject, normal_side)
				SELECT 't1', 1, 'bench-user-' || n, 'CNY', 1, 'USER_WALLET', 'C'
				FROM generate_series(1, $1::int) AS n`, accounts); err != nil {
				b.Fatal(err)
			}
			if _, err := f.ledgerPool.Exec(ctx, `
				INSERT INTO account_balances
					(account_id, available_minor, frozen_minor, pending_minor, bonus_locked_minor)
				SELECT id, 0, 0, 0, 0 FROM ledger_accounts
				WHERE tenant_id = 't1' AND user_id LIKE 'bench-user-%'`); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			report, err := f.store.CheckIntegrity(ctx, "t1", time.Now().UTC())
			if err != nil {
				b.Fatal(err)
			}
			if report.AccountsChecked != accounts || report.Mismatches != 0 {
				b.Fatalf("report=%+v, want %d clean accounts", report, accounts)
			}
			b.StopTimer()
		})
	}
}

func BenchmarkImportCSVScale(b *testing.B) {
	for _, rows := range []int{1000, 10000} {
		b.Run(fmt.Sprintf("rows=%d", rows), func(b *testing.B) {
			f := setupRecon(b)
			ctx := context.Background()
			if _, err := f.depositPool.Exec(ctx, `
				INSERT INTO deposit_orders
					(id, tenant_id, user_id, channel_id, amount_minor, currency, status,
					 channel_order_id, idempotency_key, expires_at, paid_at, created_at)
				SELECT 'bench-ord-' || n, 't1', 'u1', 'ch1', 100, 'CNY', 4,
				       'bench-ch-' || n, 'bench-key-' || n, now() + interval '1 day', now(), now()
				FROM generate_series(1, $1::int) AS n`, rows); err != nil {
				b.Fatal(err)
			}
			csvRows := make([]csvRow, 0, rows)
			for i := 1; i <= rows; i++ {
				csvRows = append(csvRows, successRow(fmt.Sprintf("bench-ch-%d", i), fmt.Sprintf("bench-ord-%d", i), 100))
			}
			data := makeCSV(b, csvRows...)
			b.ReportAllocs()
			b.ResetTimer()
			if _, err := f.store.ImportCSV(ctx, importInput(testBizDate, data)); err != nil {
				b.Fatal(err)
			}
			b.StopTimer()
		})
	}
}
