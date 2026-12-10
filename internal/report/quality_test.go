package report

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func w63RunQuality(t *testing.T, env *w63Env, types ...string) *W63QualityReport {
	t.Helper()
	report, err := env.store.RunQualityChecks(context.Background(), W63QualityRequest{
		TenantID: w63Tenant, Day: w63Date(t, w63TestDay), Currency: w63Currency,
		JobID: "w63.quality", CheckTypes: types,
	})
	if err != nil {
		t.Fatalf("RunQualityChecks(%v): %v", types, err)
	}
	return report
}

func w63AlertMetrics(report *W63QualityReport, checkType string) map[string]bool {
	out := make(map[string]bool)
	for _, result := range report.Results {
		if result.CheckType == checkType && result.Alert {
			out[result.Metric] = true
		}
	}
	return out
}

func TestW63QualityConsistencyThresholdAgainstLedger(t *testing.T) {
	env := setupW63(t)
	w63RunETL(t, env, W63LayerODS, W63LayerDWD, W63LayerDWS, W63LayerADS)
	ctx := context.Background()
	if got := w63AlertMetrics(w63RunQuality(t, env, W63CheckConsistency), W63CheckConsistency); len(got) != 0 {
		t.Fatalf("clean ledger produced alerts: %v", got)
	}
	env.exec(env.schemas.ledger, `UPDATE ledger_journals SET amount_minor=35001 WHERE journal_no='lz-deposit'`)
	if got := w63AlertMetrics(w63RunQuality(t, env, W63CheckConsistency), W63CheckConsistency); len(got) != 0 {
		t.Fatalf("0.004%% diff must not alert: %v", got)
	}
	env.exec(env.schemas.ledger, `UPDATE ledger_journals SET amount_minor=35230 WHERE journal_no='lz-deposit'`)
	report := w63RunQuality(t, env, W63CheckConsistency)
	if !w63AlertMetrics(report, W63CheckConsistency)["deposit_amount"] {
		t.Fatalf("1%% diff must alert deposit_amount: %+v", report.Results)
	}
	var persisted int
	if err := env.pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE tenant_id='t1' AND check_type='consistency' AND metric='deposit_amount' AND passed=false AND alert=true`, env.q(env.schemas.report, "data_quality_checks"))).Scan(&persisted); err != nil {
		t.Fatal(err)
	}
	if persisted == 0 {
		t.Fatal("expected persisted consistency alert")
	}
}

func TestW63QualitySixDimensions(t *testing.T) {
	env := setupW63(t)
	w63RunETL(t, env, W63LayerODS, W63LayerDWD, W63LayerDWS, W63LayerADS)
	ctx := context.Background()

	clean := w63RunQuality(t, env)
	if clean.Blocked || clean.Alerts != 0 {
		t.Fatalf("clean quality report = %+v", clean)
	}

	// 及时性：分区/任务过期告警。
	old := time.Now().UTC().Add(-48 * time.Hour)
	env.exec(env.schemas.report, `UPDATE report_dws_daily SET computed_at=$1 WHERE tenant_id='t1' AND day=DATE '2026-12-01'`, old)
	env.exec(env.schemas.report, `UPDATE etl_jobs SET last_run_at=$1 WHERE id='w63.dws'`, old)
	if !w63AlertMetrics(w63RunQuality(t, env, W63CheckTimeliness), W63CheckTimeliness)["dws_partition_freshness"] {
		t.Fatal("stale DWS partition must alert timeliness")
	}

	// 准确性：未复核抽样告警，复核后通过。
	env.exec(env.schemas.report, `INSERT INTO report_quality_samples (tenant_id,day,sample_type,sample_ref,expected_minor) VALUES ('t1',DATE '2026-12-01','ggr','b1',1000)`)
	if !w63AlertMetrics(w63RunQuality(t, env, W63CheckAccuracy), W63CheckAccuracy)["sample_review"] {
		t.Fatal("unreviewed sample must alert accuracy")
	}
	env.exec(env.schemas.report, `UPDATE report_quality_samples SET reviewer='w63-test',reviewed_at=now(),passed=true WHERE tenant_id='t1'`)
	if got := w63AlertMetrics(w63RunQuality(t, env, W63CheckAccuracy), W63CheckAccuracy); len(got) != 0 {
		t.Fatalf("reviewed samples must not alert: %v", got)
	}

	// 有效性：枚举/范围违规隔离脏数据，但不阻断下游。
	env.exec(env.schemas.report, `INSERT INTO report_dwd_orders (tenant_id,kind,order_id,user_id,currency,amount_minor,status,occurred_at) VALUES ('t1','deposit','bad-1','u9','CNY',-1,99,'2026-12-01T01:00:00Z')`)
	validity := w63RunQuality(t, env, W63CheckValidity)
	if !w63AlertMetrics(validity, W63CheckValidity)["dwd_orders_range"] || validity.Blocked {
		t.Fatalf("validity = %+v, want alert without blocking", validity)
	}
	var quarantined int
	if err := env.pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE tenant_id='t1' AND table_name='report_dwd_orders' AND row_key='deposit:bad-1'`, env.q(env.schemas.report, "report_dq_quarantine"))).Scan(&quarantined); err != nil {
		t.Fatal(err)
	}
	if quarantined != 1 {
		t.Fatalf("quarantined rows = %d, want 1", quarantined)
	}
	var dirty int
	if err := env.pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE tenant_id='t1' AND order_id='bad-1'`, env.q(env.schemas.report, "report_dwd_orders"))).Scan(&dirty); err != nil {
		t.Fatal(err)
	}
	if dirty != 0 {
		t.Fatalf("dirty row still in DWD: %d", dirty)
	}

	// 唯一性：ODS 事件主键 + DWS 业务键去重。
	uniqueness := w63RunQuality(t, env, W63CheckUniqueness)
	if uniqueness.Blocked || len(w63AlertMetrics(uniqueness, W63CheckUniqueness)) != 0 {
		t.Fatalf("uniqueness = %+v", uniqueness)
	}
	_, err := env.pool.Exec(ctx, fmt.Sprintf(`INSERT INTO %s (event_id,tenant_id,event_name,device_id,session_id,ts_client,page,module,platform,app_version,locale,currency) VALUES ('ev1','t1','promo_claim','d1','s1',now(),'p','m','web','1','zh-CN','CNY')`, env.q(env.schemas.report, "report_ods_events")))
	if err == nil {
		t.Fatal("expected ODS event dedupe by (tenant_id,event_id)")
	}
}
