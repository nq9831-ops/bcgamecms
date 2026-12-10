package report

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	testDSN        = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
	depositSchema  = "adm_report_deposit"
	withdrawSchema = "adm_report_withdraw"
	gameSchema     = "adm_report_game"
	metricSchema   = "adm_report_metrics"
	testDay        = "2026-01-15"
	nextDay        = "2026-01-16"
)

type testEnv struct {
	pool  *pgxpool.Pool
	store *Store
}

func setupReport(t *testing.T) testEnv {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, testDSN)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("ping postgres: %v", err)
	}
	for _, schema := range []string{depositSchema, withdrawSchema, gameSchema, metricSchema} {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q;`, schema, schema)); err != nil {
			t.Fatalf("reset schema %s: %v", schema, err)
		}
	}
	t.Cleanup(func() {
		for _, schema := range []string{depositSchema, withdrawSchema, gameSchema, metricSchema} {
			if _, err := pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE;`, schema)); err != nil {
				t.Errorf("drop schema %s: %v", schema, err)
			}
		}
	})
	applyReportMigration(t, depositSchema, "../../db/deposit/migrations/001_init.sql")
	applyReportMigration(t, withdrawSchema, "../../db/withdraw/migrations/001_init.sql")
	applyReportMigration(t, withdrawSchema, "../../db/withdraw/migrations/002_payout.sql")
	applyReportMigration(t, withdrawSchema, "../../db/withdraw/migrations/003_payee_display.sql")
	applyReportMigration(t, gameSchema, "../../db/game/migrations/001_init.sql")
	applyReportMigration(t, gameSchema, "../../db/game/migrations/002_settlements.sql")
	applyReportMigration(t, gameSchema, "../../db/game/migrations/003_tables.sql")
	applyReportMigration(t, gameSchema, "../../db/game/migrations/004_active_round_unique.sql")
	applyReportMigration(t, metricSchema, "../../db/report/migrations/002_metric_definitions.sql")
	execReportSQL(t, pool, depositSchema, `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
		VALUES ('channel-1', 't1', 'channel-1', 'bank', 'CNY', 1, 100000000);
		INSERT INTO deposit_orders
			(id, tenant_id, user_id, channel_id, amount_minor, credited_minor, currency, status, idempotency_key, expires_at, credited_at)
		VALUES
			('d1', 't1', 'u1', 'channel-1', 10000, 1000, 'CNY', 4, 'd1', '2026-01-16', '2026-01-15T00:00:00Z'),
			('d2', 't1', 'u2', 'channel-1', 20000, 2000, 'CNY', 4, 'd2', '2026-01-16', '2026-01-15T23:59:59.999999Z'),
			('d3', 't1', 'u3', 'channel-1', 5000, 5000, 'USD', 4, 'd3', '2026-01-16', '2026-01-15T12:00:00Z'),
			('d4', 't1', 'u4', 'channel-1', 9000, 9000, 'CNY', 5, 'd4', '2026-01-16', '2026-01-15T12:00:00Z'),
			('d5', 't2', 'u5', 'channel-1', 7000, 7000, 'CNY', 4, 'd5', '2026-01-16', '2026-01-15T12:00:00Z'),
			('d6', 't1', 'u6', 'channel-1', 8000, 8000, 'CNY', 4, 'd6', '2026-01-16', '2026-01-16T00:00:00Z'),
			('d7', 't1', 'u7', 'channel-1', 6000, 6000, 'CNY', 4, 'd7', '2026-01-16', '2026-01-14T23:59:59.999999Z');
	`)
	execReportSQL(t, pool, withdrawSchema, `
		INSERT INTO payee_accounts (id, tenant_id, user_id, name_hash, account_no_hash, verified)
		VALUES ('payee-1', 't1', 'u1', '\x00', '\x01', true);
		INSERT INTO withdrawal_orders
			(id, tenant_id, user_id, payee_id, amount_minor, fee_minor, currency, status, idempotency_key, paid_at)
		VALUES
			('w1', 't1', 'u1', 'payee-1', 300, 10, 'CNY', 5, 'w1', '2026-01-15T00:00:00Z'),
			('w2', 't1', 'u2', 'payee-1', 200, 20, 'CNY', 5, 'w2', '2026-01-15T23:59:59.999999Z'),
			('w3', 't1', 'u3', 'payee-1', 400, 10, 'USD', 5, 'w3', '2026-01-15T12:00:00Z'),
			('w4', 't1', 'u4', 'payee-1', 900, 10, 'CNY', 6, 'w4', '2026-01-15T12:00:00Z'),
			('w5', 't2', 'u5', 'payee-1', 500, 10, 'CNY', 5, 'w5', '2026-01-15T12:00:00Z'),
			('w6', 't1', 'u6', 'payee-1', 600, 10, 'CNY', 5, 'w6', '2026-01-16T00:00:00Z'),
			('w7', 't1', 'u7', 'payee-1', 700, 10, 'CNY', 5, 'w7', '2026-01-14T23:59:59.999999Z');
	`)
	execReportSQL(t, pool, gameSchema, `
		INSERT INTO bets
			(id, tenant_id, user_id, round_id, game_id, table_id, currency, total_stake_minor, total_payout_minor, odds_snapshot, status, placed_at, settled_at)
		VALUES
			('b1', 't1', 'u1', 'r1', 'g1', 'tb1', 'CNY', 1000, 3000, '{}', 4, '2026-01-14', '2026-01-15T00:00:00Z'),
			('b2', 't1', 'u2', 'r2', 'g1', 'tb1', 'CNY', 2000, NULL, '{}', 4, '2026-01-14', '2026-01-15T23:59:59.999999Z'),
			('b3', 't1', 'u3', 'r3', 'g1', 'tb1', 'USD', 3000, 3500, '{}', 4, '2026-01-14', '2026-01-15T12:00:00Z'),
			('b4', 't1', 'u4', 'r4', 'g1', 'tb1', 'CNY', 9000, 9000, '{}', 2, '2026-01-14', '2026-01-15T12:00:00Z'),
			('b5', 't2', 'u5', 'r5', 'g1', 'tb1', 'CNY', 4000, 10000, '{}', 4, '2026-01-14', '2026-01-15T12:00:00Z'),
			('b6', 't1', 'u6', 'r6', 'g1', 'tb1', 'CNY', 5000, 6000, '{}', 4, '2026-01-14', '2026-01-16T00:00:00Z'),
			('b7', 't1', 'u7', 'r7', 'g1', 'tb1', 'CNY', 6000, 7000, '{}', 4, '2026-01-14', '2026-01-14T23:59:59.999999Z'),
			('b8', 't1', 'u8', 'r8', 'g1', 'tb1', 'CNY', 7000, NULL, '{}', 2, '2026-01-15T12:00:00Z', NULL),
			('b9', 't1', 'u9', 'r9', 'g1', 'tb1', 'USD', 3000, NULL, '{}', 2, '2026-01-15T12:00:00Z', NULL);
	`)
	store, err := NewStore(pool, Config{
		DepositSchema: depositSchema, WithdrawSchema: withdrawSchema,
		GameSchema: gameSchema, MetricSchema: metricSchema,
	})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return testEnv{pool: pool, store: store}
}

func applyReportMigration(t *testing.T, schema, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read migration %s: %v", path, err)
	}
	cfg, err := pgxpool.ParseConfig(testDSN)
	if err != nil {
		t.Fatalf("parse postgres config: %v", err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("connect postgres for %s: %v", schema, err)
	}
	defer pool.Close()
	if err := pool.Ping(context.Background()); err != nil {
		t.Fatalf("ping postgres for %s: %v", schema, err)
	}
	if _, err := pool.Exec(context.Background(), string(data)); err != nil {
		t.Fatalf("apply migration %s: %v", path, err)
	}
}

func execReportSQL(t *testing.T, pool *pgxpool.Pool, schema, sql string) {
	t.Helper()
	conn, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire postgres connection: %v", err)
	}
	defer conn.Release()
	tx, err := conn.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin seed transaction: %v", err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(context.Background(), "SET LOCAL search_path TO "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatalf("set seed search_path: %v", err)
	}
	if _, err := tx.Exec(context.Background(), sql); err != nil {
		t.Fatalf("seed %s: %v", schema, err)
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit seed %s: %v", schema, err)
	}
}

func TestDailySummaryRejectsMixedCurrenciesWithoutFilter(t *testing.T) {
	env := setupReport(t)
	if got, err := env.store.DailySummary(context.Background(), "t1", mustReportDate(t, testDay)); err == nil {
		t.Fatalf("DailySummary = %+v, want mixed-currency error", got)
	}
}

func TestDailySummaryByCurrencyFiltersAllDomains(t *testing.T) {
	env := setupReport(t)
	for _, tc := range []struct {
		currency string
		want     DailySummary
	}{
		{currency: "CNY", want: DailySummary{DepositAmountMinor: 3000, DepositCount: 2, WithdrawalAmountMinor: 500, WithdrawalCount: 2, StakeAmountMinor: 7000, SettledStakeAmountMinor: 3000, PayoutAmountMinor: 3000, BetCount: 1, SettledBetCount: 2, GGRMinor: 0, NetDepositMinor: 2500}},
		{currency: "USD", want: DailySummary{DepositAmountMinor: 5000, DepositCount: 1, WithdrawalAmountMinor: 400, WithdrawalCount: 1, StakeAmountMinor: 3000, SettledStakeAmountMinor: 3000, PayoutAmountMinor: 3500, BetCount: 1, SettledBetCount: 1, GGRMinor: -500, NetDepositMinor: 4600}},
		{currency: "EUR", want: DailySummary{}},
	} {
		t.Run(tc.currency, func(t *testing.T) {
			got, err := env.store.DailySummaryByCurrency(context.Background(), "t1", mustReportDate(t, testDay), tc.currency)
			if err != nil {
				t.Fatalf("DailySummaryByCurrency: %v", err)
			}
			if got.TenantID != "t1" || got.Date != testDay || got.Currency != tc.currency ||
				got.DepositAmountMinor != tc.want.DepositAmountMinor || got.DepositCount != tc.want.DepositCount ||
				got.WithdrawalAmountMinor != tc.want.WithdrawalAmountMinor || got.WithdrawalCount != tc.want.WithdrawalCount ||
				got.StakeAmountMinor != tc.want.StakeAmountMinor || got.SettledStakeAmountMinor != tc.want.SettledStakeAmountMinor ||
				got.PayoutAmountMinor != tc.want.PayoutAmountMinor || got.BetCount != tc.want.BetCount ||
				got.SettledBetCount != tc.want.SettledBetCount || got.GGRMinor != tc.want.GGRMinor || got.NetDepositMinor != tc.want.NetDepositMinor {
				t.Fatalf("DailySummaryByCurrency = %+v, want amounts %+v", got, tc.want)
			}
		})
	}
}

func TestDailySummaryReportsSoleCurrency(t *testing.T) {
	env := setupReport(t)
	got, err := env.store.DailySummary(context.Background(), "t2", mustReportDate(t, testDay))
	if err != nil {
		t.Fatalf("DailySummary: %v", err)
	}
	if got.Currency != "CNY" {
		t.Fatalf("currency = %q, want CNY", got.Currency)
	}
}

func TestDailySummaryEmptyAndUTCInput(t *testing.T) {
	env := setupReport(t)
	got, err := env.store.DailySummary(context.Background(), "missing", time.Date(2026, 1, 15, 23, 30, 0, 0, time.FixedZone("UTC+8", 8*3600)))
	if err != nil {
		t.Fatalf("DailySummary empty: %v", err)
	}
	if got.DepositAmountMinor != 0 || got.DepositCount != 0 || got.WithdrawalAmountMinor != 0 || got.WithdrawalCount != 0 ||
		got.StakeAmountMinor != 0 || got.SettledStakeAmountMinor != 0 || got.PayoutAmountMinor != 0 ||
		got.BetCount != 0 || got.SettledBetCount != 0 || got.GGRMinor != 0 || got.NetDepositMinor != 0 {
		t.Fatalf("empty summary must be zero: %+v", got)
	}
	if got.Date != testDay {
		t.Fatalf("UTC date = %q, want %q", got.Date, testDay)
	}
}

func TestNewStoreRejectsInvalidSchemas(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), testDSN)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	defer pool.Close()
	if err := pool.Ping(context.Background()); err != nil {
		t.Fatalf("ping postgres: %v", err)
	}
	valid := Config{DepositSchema: depositSchema, WithdrawSchema: withdrawSchema, GameSchema: gameSchema, MetricSchema: metricSchema}
	for _, field := range []string{"deposit", "withdraw", "game", "metric"} {
		for _, bad := range []string{"", "public; DROP SCHEMA public", "schema.name", `schema"`, "1schema", "schema-name"} {
			cfg := valid
			switch field {
			case "deposit":
				cfg.DepositSchema = bad
			case "withdraw":
				cfg.WithdrawSchema = bad
			case "game":
				cfg.GameSchema = bad
			case "metric":
				cfg.MetricSchema = bad
			}
			if _, err := NewStore(pool, cfg); err == nil {
				t.Fatalf("NewStore accepted invalid %s schema %q", field, bad)
			}
		}
	}
}

func TestDailySummaryHTTPValidationAndSuccess(t *testing.T) {
	env := setupReport(t)
	mux := http.NewServeMux()
	env.store.RegisterRoutes(mux)
	for _, tc := range []struct {
		name, target string
		status       int
	}{
		{name: "missing tenant", target: "/v1/admin/reports/daily?date=" + testDay, status: http.StatusBadRequest},
		{name: "missing date", target: "/v1/admin/reports/daily?tenant_id=t1", status: http.StatusBadRequest},
		{name: "invalid date", target: "/v1/admin/reports/daily?tenant_id=t1&date=2026-02-30", status: http.StatusBadRequest},
		{name: "wrong date format", target: "/v1/admin/reports/daily?tenant_id=t1&date=2026-1-5", status: http.StatusBadRequest},
		{name: "mixed currencies", target: "/v1/admin/reports/daily?tenant_id=t1&date=" + testDay, status: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.target, nil))
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
			}
		})
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/admin/reports/daily?tenant_id=t1&date="+testDay+"&currency=USD", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("Content-Type = %q", rec.Header().Get("Content-Type"))
	}
	var got DailySummary
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got.Currency != "USD" || got.DepositAmountMinor != 5000 || got.WithdrawalAmountMinor != 400 || got.StakeAmountMinor != 3000 || got.PayoutAmountMinor != 3500 || got.GGRMinor != -500 || got.NetDepositMinor != 4600 || got.GeneratedAt.IsZero() {
		t.Fatalf("response = %+v", got)
	}
	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw response: %v", err)
	}
	if raw["settled_stake_amount_minor"] != float64(3000) || raw["settled_bet_count"] != float64(1) {
		t.Fatalf("settled metrics missing or incorrect: %v", raw)
	}
}

func TestDailySummaryHTTPQueryErrorReturns500(t *testing.T) {
	env := setupReport(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	mux := http.NewServeMux()
	env.store.RegisterRoutes(mux)
	rec := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/v1/admin/reports/daily?tenant_id=t1&date="+testDay, nil).WithContext(ctx)
	mux.ServeHTTP(rec, request)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500: %s", rec.Code, rec.Body.String())
	}
}

func TestMetricsReturnsNineDefinitions(t *testing.T) {
	env := setupReport(t)
	metrics, err := env.store.Metrics(context.Background())
	if err != nil {
		t.Fatalf("Metrics: %v", err)
	}
	if len(metrics) != 9 {
		t.Fatalf("len(Metrics) = %d, want 9", len(metrics))
	}
	want := map[string]struct {
		formula string
		sources []string
	}{
		"deposit_amount":       {formula: "SUM(credited_minor)", sources: []string{"deposit_orders"}},
		"deposit_count":        {formula: "COUNT(*)", sources: []string{"deposit_orders"}},
		"withdrawal_amount":    {formula: "SUM(amount_minor)", sources: []string{"withdrawal_orders"}},
		"withdrawal_count":     {formula: "COUNT(*)", sources: []string{"withdrawal_orders"}},
		"stake_amount":         {formula: "SUM(total_stake_minor) FILTER (WHERE status IN (2,4))", sources: []string{"bets"}},
		"settled_stake_amount": {formula: "SUM(total_stake_minor) FILTER (WHERE status = 4)", sources: []string{"bets"}},
		"payout_amount":        {formula: "SUM(COALESCE(total_payout_minor, 0))", sources: []string{"bets"}},
		"ggr":                  {formula: "settled_stake_amount - payout_amount", sources: []string{"bets"}},
		"net_deposit":          {formula: "deposit_amount - withdrawal_amount", sources: []string{"deposit_orders", "withdrawal_orders"}},
	}
	seen := make(map[string]bool)
	for _, metric := range metrics {
		expected, ok := want[metric.Code]
		if !ok || seen[metric.Code] {
			t.Fatalf("unexpected or duplicate metric: %+v", metric)
		}
		seen[metric.Code] = true
		if metric.Formula != expected.formula || !reflect.DeepEqual(metric.SourceTables, expected.sources) || metric.Owner != "w09" || metric.Version != 1 || metric.Status != 1 || metric.Name == "" || metric.Category == "" || metric.Definition == "" {
			t.Fatalf("metric %s = %+v, want formula %q sources %v", metric.Code, metric, expected.formula, expected.sources)
		}
	}
}

func TestMetricsHTTP(t *testing.T) {
	env := setupReport(t)
	mux := http.NewServeMux()
	env.store.RegisterRoutes(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/admin/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var metrics []MetricDefinition
	if err := json.Unmarshal(rec.Body.Bytes(), &metrics); err != nil {
		t.Fatalf("decode metrics: %v", err)
	}
	if len(metrics) != 9 {
		t.Fatalf("metrics count = %d, want 9", len(metrics))
	}
}

func mustReportDate(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.DateOnly, value)
	if err != nil {
		t.Fatalf("parse date: %v", err)
	}
	return parsed
}
