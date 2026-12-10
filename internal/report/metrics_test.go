package report

import (
	"context"
	"fmt"
	"math"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	w63DefaultDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
	w63TestDay    = "2026-12-01"
	w63Tenant     = "t1"
	w63Currency   = "CNY"
)

var w63SchemaSeq atomic.Int64

type w63TestSchemas struct {
	report, deposit, withdraw, game, ledger, support string
}

type w63Env struct {
	dsn     string
	schemas w63TestSchemas
	pool    *pgxpool.Pool
	store   *W63Store
}

func w63DSN() string {
	if dsn := os.Getenv("TEST_DATABASE_URL"); dsn != "" {
		return dsn
	}
	return w63DefaultDSN
}

func w63Date(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.DateOnly, value)
	if err != nil {
		t.Fatalf("parse date %q: %v", value, err)
	}
	return parsed
}

func setupW63(t *testing.T) *w63Env {
	t.Helper()
	ctx := context.Background()
	dsn := w63DSN()
	id := w63SchemaSeq.Add(1)
	schemas := w63TestSchemas{
		report:   fmt.Sprintf("w63_%d_report", id),
		deposit:  fmt.Sprintf("w63_%d_deposit", id),
		withdraw: fmt.Sprintf("w63_%d_withdraw", id),
		game:     fmt.Sprintf("w63_%d_game", id),
		ledger:   fmt.Sprintf("w63_%d_ledger", id),
		support:  fmt.Sprintf("w63_%d_support", id),
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("ping postgres: %v", err)
	}
	all := []string{schemas.report, schemas.deposit, schemas.withdraw, schemas.game, schemas.ledger, schemas.support}
	for _, schema := range all {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q;`, schema, schema)); err != nil {
			t.Fatalf("reset schema %s: %v", schema, err)
		}
	}
	t.Cleanup(func() {
		for _, schema := range all {
			if _, err := pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE;`, schema)); err != nil {
				t.Errorf("drop schema %s: %v", schema, err)
			}
		}
	})
	for _, item := range []struct {
		schema string
		paths  []string
	}{
		{schemas.report, []string{
			"../../db/report/migrations/002_metric_definitions.sql",
			"../../db/report/migrations/003_telemetry_ods.sql",
			"../../db/report/migrations/004_report_layering.sql",
			"../../db/report/migrations/005_metrics_layer.sql",
		}},
		{schemas.deposit, []string{"../../db/deposit/migrations/001_init.sql"}},
		{schemas.withdraw, []string{"../../db/withdraw/migrations/001_init.sql"}},
		{schemas.game, []string{
			"../../db/game/migrations/001_init.sql",
			"../../db/game/migrations/002_settlements.sql",
			"../../db/game/migrations/004_active_round_unique.sql",
			"../../db/game/migrations/017_bob_schema.sql",
		}},
		{schemas.ledger, []string{"../../db/ledger/migrations/001_init.sql"}},
		{schemas.support, []string{
			"../../db/support/migrations/001_tickets.sql",
			"../../db/support/migrations/002_cs_schema.sql",
		}},
	} {
		for _, path := range item.paths {
			w63ApplyMigration(t, dsn, item.schema, path)
		}
	}
	env := &w63Env{dsn: dsn, schemas: schemas, pool: pool}
	env.seed()
	store, err := NewW63Store(pool, W63Config{
		ReportSchema: schemas.report, DepositSchema: schemas.deposit,
		WithdrawSchema: schemas.withdraw, GameSchema: schemas.game,
		LedgerSchema: schemas.ledger, SupportSchema: schemas.support,
	})
	if err != nil {
		t.Fatalf("NewW63Store: %v", err)
	}
	env.store = store
	facts := []W63MetricFact{
		{TenantID: w63Tenant, Day: w63Date(t, w63TestDay), Currency: w63Currency, FactCode: "bonus_cost", Dimension: "tenant", DimensionID: w63Tenant, EventKey: "bonus-1", AmountMinor: 100, SourceTable: "fixture"},
		{TenantID: w63Tenant, Day: w63Date(t, w63TestDay), Currency: w63Currency, FactCode: "commission_cost", Dimension: "tenant", DimensionID: w63Tenant, EventKey: "commission-1", AmountMinor: 200, SourceTable: "fixture"},
		{TenantID: w63Tenant, Day: w63Date(t, w63TestDay), Currency: w63Currency, FactCode: "tax_cost", Dimension: "tenant", DimensionID: w63Tenant, EventKey: "tax-1", AmountMinor: 50, SourceTable: "fixture"},
		{TenantID: w63Tenant, Day: w63Date(t, w63TestDay), Currency: w63Currency, FactCode: "promo_cost", Dimension: "tenant", DimensionID: w63Tenant, EventKey: "promo-cost-1", AmountMinor: 1000, SourceTable: "fixture"},
		{TenantID: w63Tenant, Day: w63Date(t, w63TestDay), Currency: w63Currency, FactCode: "registered_users", Dimension: "tenant", DimensionID: w63Tenant, EventKey: "reg-1", Count: 5, SourceTable: "fixture"},
		{TenantID: w63Tenant, Day: w63Date(t, w63TestDay), Currency: w63Currency, FactCode: "d7_cohort_users", Dimension: "tenant", DimensionID: w63Tenant, EventKey: "cohort-1", Count: 5, SourceTable: "fixture"},
		{TenantID: w63Tenant, Day: w63Date(t, w63TestDay), Currency: w63Currency, FactCode: "d7_retained_users", Dimension: "tenant", DimensionID: w63Tenant, EventKey: "retained-1", Count: 3, SourceTable: "fixture"},
		{TenantID: w63Tenant, Day: w63Date(t, w63TestDay), Currency: w63Currency, FactCode: "turnover_target", Dimension: "tenant", DimensionID: w63Tenant, EventKey: "target-1", AmountMinor: 20000, SourceTable: "fixture"},
		{TenantID: w63Tenant, Day: w63Date(t, w63TestDay), Currency: w63Currency, FactCode: "risk_hit", Dimension: "tenant", DimensionID: w63Tenant, EventKey: "risk-hit-1", Count: 2, SourceTable: "fixture"},
		{TenantID: w63Tenant, Day: w63Date(t, w63TestDay), Currency: w63Currency, FactCode: "risk_check", Dimension: "tenant", DimensionID: w63Tenant, EventKey: "risk-check-1", Count: 10, SourceTable: "fixture"},
		{TenantID: w63Tenant, Day: w63Date(t, w63TestDay), Currency: w63Currency, FactCode: "risk_false_positive", Dimension: "tenant", DimensionID: w63Tenant, EventKey: "risk-fp-1", Count: 1, SourceTable: "fixture"},
	}
	if err := store.UpsertMetricFacts(ctx, facts); err != nil {
		t.Fatalf("seed facts: %v", err)
	}
	if err := store.UpsertFXRate(ctx, w63Tenant, w63Date(t, w63TestDay), w63Currency, "USD", "0.14", "fixture rate"); err != nil {
		t.Fatalf("seed fx rate: %v", err)
	}
	env.exec(schemas.report, `INSERT INTO report_definitions (id,tenant_id,code,name,metrics,dimensions,owner,status) VALUES ('r1','t1','daily','经营日报',ARRAY['ggr'],ARRAY['tenant'],'w63',1)`)
	return env
}

func w63ApplyMigration(t *testing.T, dsn, schema, path string) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read migration %s: %v", path, err)
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(context.Background(), string(body)); err != nil {
		t.Fatalf("apply %s: %v", path, err)
	}
}

func (e *w63Env) q(schema, table string) string {
	return pgx.Identifier{schema, table}.Sanitize()
}

func (e *w63Env) exec(schema, sql string, args ...any) {
	e.tHelper()
	ctx := context.Background()
	conn, err := e.pool.Acquire(ctx)
	if err != nil {
		panic(err)
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		panic(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SET LOCAL search_path TO "+pgx.Identifier{schema}.Sanitize()); err != nil {
		panic(err)
	}
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		panic(fmt.Sprintf("exec in %s: %v: %s", schema, err, sql))
	}
	if err := tx.Commit(ctx); err != nil {
		panic(err)
	}
}

func (e *w63Env) tHelper() {}

func (e *w63Env) seed() {
	ctx := context.Background()
	s := e.schemas
	conn, err := e.pool.Acquire(ctx)
	if err != nil {
		panic(err)
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		panic(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SET LOCAL search_path TO "+pgx.Identifier{s.ledger}.Sanitize()); err != nil {
		panic(err)
	}
	var tenantID string
	if err := tx.QueryRow(ctx, fmt.Sprintf(`INSERT INTO %s (id,name,base_currency) VALUES ('t1','t1','CNY') RETURNING id`, e.q(s.ledger, "tenants"))).Scan(&tenantID); err != nil {
		panic(err)
	}
	var walletID, platformID int64
	if err := tx.QueryRow(ctx, fmt.Sprintf(`INSERT INTO %s (tenant_id,owner_type,user_id,currency,kind,subject,normal_side) VALUES ('t1',1,'u1','CNY',1,'USER_WALLET','C') RETURNING id`, e.q(s.ledger, "ledger_accounts"))).Scan(&walletID); err != nil {
		panic(err)
	}
	if err := tx.QueryRow(ctx, fmt.Sprintf(`INSERT INTO %s (tenant_id,owner_type,currency,kind,subject,normal_side) VALUES ('t1',2,'CNY',5,'PLATFORM_REVENUE','C') RETURNING id`, e.q(s.ledger, "ledger_accounts"))).Scan(&platformID); err != nil {
		panic(err)
	}
	for _, accountID := range []int64{walletID, platformID} {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`INSERT INTO %s (account_id) VALUES ($1)`, e.q(s.ledger, "account_balances")), accountID); err != nil {
			panic(err)
		}
	}
	ledgerRows := []struct {
		no, biz string
		amount  int64
	}{{"lz-deposit", "deposit", 35000}, {"lz-withdraw", "withdraw", 5000}, {"lz-bet", "bet", 45000}, {"lz-payout", "payout", 44000}}
	for _, row := range ledgerRows {
		var journalID int64
		sql := fmt.Sprintf(`INSERT INTO %s (journal_no,tenant_id,biz_type,biz_ref,currency,amount_minor,operator_type,created_at) VALUES ($1,'t1',$2,$3,'CNY',$4,2,$5) RETURNING id`, e.q(s.ledger, "ledger_journals"))
		if err := tx.QueryRow(ctx, sql, row.no, row.biz, row.no, row.amount, w63TestDay).Scan(&journalID); err != nil {
			panic(err)
		}
		for _, entry := range []struct {
			account int64
			dir     string
		}{{platformID, "D"}, {walletID, "C"}} {
			if _, err := tx.Exec(ctx, fmt.Sprintf(`INSERT INTO %s (journal_id,account_id,bucket,direction,amount_minor) VALUES ($1,$2,1,$3,$4)`, e.q(s.ledger, "ledger_postings")), journalID, entry.account, entry.dir, row.amount); err != nil {
				panic(err)
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		panic(err)
	}
	e.exec(s.deposit, `
		INSERT INTO payment_channels (id,tenant_id,code,type,currency,fee_bp,min_minor,max_minor)
		VALUES ('c1','t1','c1','bank','CNY',0,1,100000000),('c2','t1','c2','bank','CNY',0,1,100000000);
		INSERT INTO deposit_orders (id,tenant_id,user_id,channel_id,amount_minor,credited_minor,currency,status,idempotency_key,is_first_deposit,expires_at,credited_at)
		VALUES
		 ('d1','t1','u1','c1',10000,10000,'CNY',4,'d1',true,'2026-12-02','2026-12-01T01:00:00Z'),
		 ('d2','t1','u1','c1',5000,5000,'CNY',4,'d2',false,'2026-12-02','2026-12-01T02:00:00Z'),
		 ('d3','t1','u2','c2',20000,20000,'CNY',4,'d3',true,'2026-12-02','2026-12-01T03:00:00Z'),
		 ('d4','t1','u3','c1',8000,8000,'CNY',5,'d4',false,'2026-12-02','2026-12-01T04:00:00Z'),
		 ('d5','t1','u3','c1',7000,7000,'CNY',4,'d5',false,'2026-12-02','2026-12-02T01:00:00Z'),
		 ('du','t1','uu','c2',1000,1000,'USD',4,'du',false,'2026-12-02','2026-12-01T05:00:00Z');
	`)
	e.exec(s.withdraw, `
		INSERT INTO payee_accounts (id,tenant_id,user_id,name_hash,account_no_hash,verified)
		VALUES ('p1','t1','u1','\x00','\x01',true);
		INSERT INTO withdrawal_orders (id,tenant_id,user_id,payee_id,amount_minor,currency,status,idempotency_key,paid_at)
		VALUES
		 ('w1','t1','u1','p1',3000,'CNY',5,'w1','2026-12-01T06:00:00Z'),
		 ('w2','t1','u2','p1',2000,'CNY',5,'w2','2026-12-01T07:00:00Z'),
		 ('w3','t1','u3','p1',1000,'CNY',6,'w3','2026-12-01T08:00:00Z');
	`)
	e.exec(s.game, `
		INSERT INTO bets (id,tenant_id,user_id,round_id,game_id,table_id,currency,total_stake_minor,total_payout_minor,odds_snapshot,status,placed_at,settled_at)
		VALUES
		 ('b1','t1','u1','r1','g1','tb1','CNY',10000,12000,'{"odds":1.5,"campaign_id":"p1"}',4,'2026-11-30','2026-12-01T01:00:00Z'),
		 ('b2','t1','u2','r2','g1','tb1','CNY',20000,20000,'{"odds":2.0}',4,'2026-11-30','2026-12-01T02:00:00Z'),
		 ('b3','t1','u3','r3','g1','tb1','CNY',5000,0,'{"odds":1.005}',4,'2026-11-30','2026-12-01T03:00:00Z'),
		 ('b4','t1','u1','r4','g2','tb1','CNY',7000,9000,'{"odds":1.2,"campaign_id":"p2"}',4,'2026-11-30','2026-12-01T04:00:00Z'),
		 ('b5','t1','u4','r5','g1','tb1','CNY',3000,3000,'{"odds":2.0}',4,'2026-11-30','2026-12-01T05:00:00Z'),
		 ('b6','t1','u2','r6','g1','tb1','CNY',4000,6000,'{"odds":2.0}',4,'2026-11-30','2026-12-02T01:00:00Z'),
		 ('b7','t1','u1','r7','g1','tb1','CNY',1000,NULL,'{"odds":2.0}',2,'2026-12-01T06:00:00Z',NULL),
		 ('bu','t1','uu','ru','g1','tb1','USD',1000,1100,'{"odds":2.0}',4,'2026-11-30','2026-12-01T07:00:00Z');
		INSERT INTO bet_items (bet_id,item_no,placed_at,bet_type,selection,stake_minor,odds_snapshot,status)
		VALUES ('b5',1,'2026-11-30','single','draw',3000,'2.0',4);
	`)
	e.exec(s.support, `
		INSERT INTO tickets (id,ticket_no,tenant_id,user_id,type,status,priority,subject,description,first_response_at,sla_first_response_at,resolved_at,created_at)
		VALUES
		 ('tk1','TK1','t1','u1','dispute',5,1,'d1','d1','2026-12-01T00:05:00Z','2026-12-01T00:15:00Z','2026-12-01T02:00:00Z','2026-12-01T00:00:00Z'),
		 ('tk2','TK2','t1','u2','deposit',6,2,'w1','w1','2026-12-01T01:00:00Z','2026-12-01T00:15:00Z','2026-12-01T10:00:00Z','2026-12-01T00:00:00Z'),
		 ('tk3','TK3','t1','u3','dispute',5,2,'d2','d2','2026-12-01T02:00:00Z','2026-12-01T00:15:00Z','2026-12-01T04:00:00Z','2026-12-01T00:00:00Z'),
		 ('tk4','TK4','t1','u4','withdraw',5,3,'w2','w2',NULL,NULL,NULL,'2026-12-02T00:00:00Z');
		INSERT INTO ticket_events (tenant_id,ticket_id,event_type,actor_type,visibility,meta)
		VALUES
		 ('t1','tk1','dispute_decision',2,2,'{"result":"upheld"}'::jsonb),
		 ('t1','tk3','dispute_decision',2,2,'{"result":"rejected"}'::jsonb);
	`)
	e.exec(s.report, `
		INSERT INTO report_ods_events (event_id,tenant_id,event_name,device_id,session_id,ts_client,ts_server,page,module,platform,app_version,locale,currency,attributes)
		VALUES ('ev1','t1','promo_claim','d1','s1','2026-12-01T01:00:00Z','2026-12-01T01:00:00Z','promo','promo','web','1.0','zh-CN','CNY','{"campaign_id":"p1"}'::jsonb);
	`)
}

func w63RunETL(t *testing.T, env *w63Env, layers ...string) W63ETLResult {
	t.Helper()
	result, err := env.store.RunETL(context.Background(), W63ETLRequest{
		TenantID: w63Tenant, Day: w63Date(t, w63TestDay), Currency: w63Currency, Layers: layers,
	})
	if err != nil {
		t.Fatalf("RunETL(%v): %v", layers, err)
	}
	return result
}

func w63Values(t *testing.T, env *w63Env) map[string]W63MetricValue {
	t.Helper()
	values, err := env.store.MetricValues(context.Background(), w63Tenant, w63Date(t, w63TestDay), w63Currency)
	if err != nil {
		t.Fatalf("MetricValues: %v", err)
	}
	out := make(map[string]W63MetricValue)
	for _, value := range values {
		if value.Dimension == "tenant" {
			out[value.MetricCode] = value
		}
	}
	return out
}

func TestW63MetricDictionaryGovernanceAndRequiredCodes(t *testing.T) {
	env := setupW63(t)
	metrics, err := env.store.MetricDictionary(context.Background(), w63Tenant)
	if err != nil {
		t.Fatalf("MetricDictionary: %v", err)
	}
	seen := make(map[string]bool)
	for _, metric := range metrics {
		if seen[metric.Code] {
			t.Fatalf("duplicate metric code %q", metric.Code)
		}
		seen[metric.Code] = true
		if metric.Owner == "" || metric.Version < 1 || metric.Definition == "" || metric.Formula == "" ||
			len(metric.SourceTables) == 0 || len(metric.LineageTables) == 0 || len(metric.LineageTasks) == 0 {
			t.Fatalf("metric %s missing governance fields: %+v", metric.Code, metric)
		}
	}
	for _, code := range append([]string{}, W63RequiredMetrics...) {
		metric, ok := w63MetricByCode(metrics, code)
		if !ok {
			t.Fatalf("required metric %s missing", code)
		}
		if metric.ReviewStatus != W63ReviewApproved {
			t.Fatalf("metric %s review = %q, want %q", code, metric.ReviewStatus, W63ReviewApproved)
		}
	}
	for _, code := range W63CSFixtureMetrics {
		metric, ok := w63MetricByCode(metrics, code)
		if !ok {
			t.Fatalf("CS fixture metric %s missing", code)
		}
		if metric.ReviewStatus != W63ReviewFixturePending {
			t.Fatalf("CS metric %s review = %q, want fixture_pending", code, metric.ReviewStatus)
		}
	}
}

func w63MetricByCode(metrics []W63Metric, code string) (W63Metric, bool) {
	for _, metric := range metrics {
		if metric.Code == code {
			return metric, true
		}
	}
	return W63Metric{}, false
}

func TestW63UpsertMetricDefinitionVersioningAndDeprecation(t *testing.T) {
	env := setupW63(t)
	ctx := context.Background()
	all, err := env.store.MetricDictionary(ctx, w63Tenant)
	if err != nil {
		t.Fatal(err)
	}
	ggr, ok := w63MetricByCode(all, "ggr")
	if !ok {
		t.Fatal("ggr missing")
	}
	next := ggr
	next.Version = 2
	next.Definition = "账务 GGR v2：按币种不折算，口径变更升版本。"
	if err := env.store.UpsertMetricDefinition(ctx, w63Tenant, next); err != nil {
		t.Fatalf("UpsertMetricDefinition v2: %v", err)
	}
	all, err = env.store.MetricDictionary(ctx, w63Tenant)
	if err != nil {
		t.Fatal(err)
	}
	updated, _ := w63MetricByCode(all, "ggr")
	if updated.Version != 2 || updated.Definition != next.Definition {
		t.Fatalf("updated ggr = %+v", updated)
	}
	var versions int
	if err := env.pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE tenant_id=$1 AND code='ggr' AND version=1`, env.q(env.schemas.report, "metric_versions")), w63Tenant).Scan(&versions); err != nil {
		t.Fatal(err)
	}
	if versions != 1 {
		t.Fatalf("old version rows = %d, want 1", versions)
	}
	var reportVersion int
	if err := env.pool.QueryRow(ctx, fmt.Sprintf(`SELECT metric_version FROM %s WHERE tenant_id='t1' AND code='daily'`, env.q(env.schemas.report, "report_definitions"))).Scan(&reportVersion); err != nil {
		t.Fatal(err)
	}
	if reportVersion != 2 {
		t.Fatalf("report_definitions.metric_version = %d, want 2", reportVersion)
	}
	stale := next
	stale.Version = 1
	if err := env.store.UpsertMetricDefinition(ctx, w63Tenant, stale); err == nil {
		t.Fatal("expected lower version to be rejected")
	}
	deprecated := W63Metric{
		Code: "deprecated_probe", Name: "废弃探针", Category: "derived", Definition: "测试废弃保留", Formula: "1",
		SourceTables: []string{"report_dwd_bets"}, LineageTables: []string{"report_dwd_bets"},
		LineageTasks: []string{"w63.dwd"}, Owner: "w63", Version: 1, Status: W63MetricStatusDeprecated,
		ReviewStatus: W63ReviewApproved, ReviewedBy: "w63-test",
	}
	if err := env.store.UpsertMetricDefinition(ctx, w63Tenant, deprecated); err != nil {
		t.Fatalf("upsert deprecated: %v", err)
	}
	all, err = env.store.MetricDictionary(ctx, w63Tenant)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := w63MetricByCode(all, "deprecated_probe")
	if !ok || got.DeprecatedAt == nil || got.RetentionUntil == nil {
		t.Fatalf("deprecated metric = %+v", got)
	}
	want := got.DeprecatedAt.AddDate(0, 6, 0)
	if math.Abs(got.RetentionUntil.Sub(want).Seconds()) > 2 {
		t.Fatalf("retention = %v, want %v", got.RetentionUntil, want)
	}
}

func TestW63ComputedMetricsNoCurrencyConversionAndGGRSeparation(t *testing.T) {
	env := setupW63(t)
	w63RunETL(t, env, W63LayerODS, W63LayerDWD, W63LayerDWS)
	values := w63Values(t, env)
	want := map[string]int64{
		"ggr":                  1000,
		"ggr_mkt":              -4000,
		"valid_turnover":       17000,
		"ngr":                  650,
		"bonus_cost":           100,
		"commission_cost":      200,
		"arpu":                 162500000,
		"arppu":                325000000,
		"ftd_rate":             400000,
		"redeposit_rate":       500000,
		"retention_d7":         600000,
		"turnover_completion":  850000,
		"channel_success_rate": 750000,
		"promo_roi":            -5000000,
		"risk_hit_rate":        200000,
		"risk_false_positive":  500000,
	}
	for _, code := range W63RequiredMetrics {
		got, ok := values[code]
		if !ok {
			t.Fatalf("metric %s missing from DWS", code)
		}
		if got.Value != want[code] {
			t.Fatalf("metric %s = %d, want %d", code, got.Value, want[code])
		}
		if got.Scale != W63RatioScale && got.Scale != W63AmountScale {
			t.Fatalf("metric %s scale = %d", code, got.Scale)
		}
	}
	var usdRows int
	if err := env.pool.QueryRow(context.Background(), fmt.Sprintf(`SELECT count(*) FROM %s WHERE tenant_id='t1' AND day=DATE '2026-12-01' AND currency='USD'`, env.q(env.schemas.report, "report_dws_daily"))).Scan(&usdRows); err != nil {
		t.Fatal(err)
	}
	if usdRows != 0 {
		t.Fatalf("CNY ETL produced %d USD rows: storage must not convert currency", usdRows)
	}
	env.exec(env.schemas.report, `UPDATE report_dwd_bets SET campaign_id='' WHERE tenant_id='t1' AND bet_id='b1'`)
	w63RunETL(t, env, W63LayerDWS)
	values = w63Values(t, env)
	if values["ggr"].Value != 1000 || values["ggr_mkt"].Value != -2000 {
		t.Fatalf("after campaign change ggr=%d ggr_mkt=%d, want 1000/-2000", values["ggr"].Value, values["ggr_mkt"].Value)
	}
	display, err := env.store.DisplayAmount(context.Background(), w63Tenant, w63Date(t, w63TestDay), "CNY", "USD", 10000)
	if err != nil {
		t.Fatalf("DisplayAmount: %v", err)
	}
	if display.ValueMinor != 1400 || !display.Estimated || !strings.Contains(display.Note, "估算") {
		t.Fatalf("display = %+v", display)
	}
	values = w63Values(t, env)
	if values["ggr"].Value != 1000 {
		t.Fatalf("display conversion changed computed GGR: %d", values["ggr"].Value)
	}
}

func TestW63UpsertMetricFactsIdempotent(t *testing.T) {
	env := setupW63(t)
	fact := W63MetricFact{
		TenantID: w63Tenant, Day: w63Date(t, w63TestDay), Currency: w63Currency,
		FactCode: "bonus_cost", Dimension: "tenant", DimensionID: w63Tenant,
		EventKey: "bonus-1", AmountMinor: 999, SourceTable: "fixture",
	}
	if err := env.store.UpsertMetricFacts(context.Background(), []W63MetricFact{fact}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := env.pool.QueryRow(context.Background(), fmt.Sprintf(`SELECT count(*) FROM %s WHERE tenant_id=$1 AND fact_code='bonus_cost' AND event_key='bonus-1'`, env.q(env.schemas.report, "report_dwd_metric_facts")), w63Tenant).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("fact rows = %d, want 1 (idempotent upsert)", count)
	}
}
