package report

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestW63ETLAllLayersIdempotentAndADSNotManual(t *testing.T) {
	env := setupW63(t)
	ctx := context.Background()
	first := w63RunETL(t, env, W63LayerODS, W63LayerDWD, W63LayerDWS, W63LayerADS)
	if len(first.Jobs) != 4 {
		t.Fatalf("jobs = %d, want 4: %+v", len(first.Jobs), first.Jobs)
	}
	for _, job := range first.Jobs {
		if job.LastStatus != W63JobSuccess {
			t.Fatalf("job %s status = %d, want success: %+v", job.JobID, job.LastStatus, job)
		}
	}
	env.exec(env.schemas.report, `UPDATE report_ads_daily_business SET deposit_minor=1 WHERE tenant_id='t1' AND day=DATE '2026-12-01' AND currency='CNY'`)
	w63RunETL(t, env, W63LayerADS)
	var deposit int64
	if err := env.pool.QueryRow(ctx, fmt.Sprintf(`SELECT deposit_minor FROM %s WHERE tenant_id='t1' AND day=DATE '2026-12-01' AND currency='CNY'`, env.q(env.schemas.report, "report_ads_daily_business"))).Scan(&deposit); err != nil {
		t.Fatal(err)
	}
	if deposit != 35000 {
		t.Fatalf("ADS deposit = %d, want 35000 rebuilt from DWS (ADS must not be hand-edited)", deposit)
	}
	var before int
	if err := env.pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE tenant_id='t1' AND day=DATE '2026-12-01' AND currency='CNY'`, env.q(env.schemas.report, "report_dws_daily"))).Scan(&before); err != nil {
		t.Fatal(err)
	}
	second := w63RunETL(t, env, W63LayerODS, W63LayerDWD, W63LayerDWS, W63LayerADS)
	if second.RowsOut["dws"] != first.RowsOut["dws"] || second.RowsOut["ads"] != first.RowsOut["ads"] {
		t.Fatalf("second run rows = %+v, first = %+v", second.RowsOut, first.RowsOut)
	}
	var after int
	if err := env.pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE tenant_id='t1' AND day=DATE '2026-12-01' AND currency='CNY'`, env.q(env.schemas.report, "report_dws_daily"))).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("DWS rows after second run = %d, want %d", after, before)
	}
	var jobs int
	if err := env.pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s`, env.q(env.schemas.report, "etl_jobs"))).Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	if jobs != 4 {
		t.Fatalf("etl_jobs rows = %d, want 4", jobs)
	}
	var events int
	if err := env.pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE tenant_id='t1' AND day=DATE '2026-12-01' AND fact_code='promo_claim'`, env.q(env.schemas.report, "report_dwd_metric_facts"))).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 1 {
		t.Fatalf("deduped ODS events = %d, want 1", events)
	}
}

func TestW63DWSRecomputesFromDWD(t *testing.T) {
	env := setupW63(t)
	w63RunETL(t, env, W63LayerODS, W63LayerDWD, W63LayerDWS)
	before := w63Values(t, env)
	env.exec(env.schemas.report, `DELETE FROM report_dws_daily WHERE tenant_id='t1' AND day=DATE '2026-12-01' AND currency='CNY'`)
	w63RunETL(t, env, W63LayerDWS)
	after := w63Values(t, env)
	for code, want := range before {
		got, ok := after[code]
		if !ok || got.Value != want.Value {
			t.Fatalf("recompute %s = %+v, want %+v", code, got, want)
		}
	}
}

func TestW63CompletenessBlocksDownstream(t *testing.T) {
	env := setupW63(t)
	w63RunETL(t, env, W63LayerDWD)
	env.exec(env.schemas.report, `DELETE FROM report_dwd_bets WHERE tenant_id='t1' AND bet_id='b1'`)
	_, err := env.store.RunETL(context.Background(), W63ETLRequest{
		TenantID: w63Tenant, Day: w63Date(t, w63TestDay), Currency: w63Currency, Layers: []string{W63LayerDWS},
	})
	if !errors.Is(err, ErrW63QualityBlocked) {
		t.Fatalf("RunETL(dws) error = %v, want ErrW63QualityBlocked", err)
	}
	var dwsRows int
	if err := env.pool.QueryRow(context.Background(), fmt.Sprintf(`SELECT count(*) FROM %s WHERE tenant_id='t1' AND day=DATE '2026-12-01'`, env.q(env.schemas.report, "report_dws_daily"))).Scan(&dwsRows); err != nil {
		t.Fatal(err)
	}
	if dwsRows != 0 {
		t.Fatalf("DWS rows = %d, want 0 after completeness block", dwsRows)
	}
	var failed int
	if err := env.pool.QueryRow(context.Background(), fmt.Sprintf(`SELECT count(*) FROM %s WHERE tenant_id='t1' AND check_type='completeness' AND passed=false AND blocking=true`, env.q(env.schemas.report, "data_quality_checks"))).Scan(&failed); err != nil {
		t.Fatal(err)
	}
	if failed == 0 {
		t.Fatal("expected persisted blocking completeness failure")
	}
}

func TestW63ETLRecordsJobFailure(t *testing.T) {
	env := setupW63(t)
	broken := *env.store
	broken.cfg.SupportSchema = "w63_missing_support"
	_, err := broken.RunETL(context.Background(), W63ETLRequest{
		TenantID: w63Tenant, Day: w63Date(t, w63TestDay), Currency: w63Currency, Layers: []string{W63LayerDWD},
	})
	if err == nil {
		t.Fatal("expected DWD ETL failure with missing support schema")
	}
	var status int16
	if err := env.pool.QueryRow(context.Background(), fmt.Sprintf(`SELECT last_status FROM %s WHERE id='w63.dwd'`, env.q(env.schemas.report, "etl_jobs"))).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != W63JobFailed {
		t.Fatalf("etl_jobs.last_status = %d, want %d", status, W63JobFailed)
	}
}

func TestW63CSFixtureMetricsFromFrozenContract(t *testing.T) {
	env := setupW63(t)
	w63RunETL(t, env, W63LayerODS, W63LayerDWD, W63LayerDWS)
	values := w63Values(t, env)
	want := map[string]int64{
		"cs_dispute_rate": 666667,
		"cs_win_rate":     500000,
		"cs_handle_hours": 3000000,
		"cs_sla_rate":     333333,
	}
	for code, expected := range want {
		got, ok := values[code]
		if !ok {
			t.Fatalf("CS fixture metric %s missing", code)
		}
		if got.Value != expected {
			t.Fatalf("CS fixture metric %s = %d, want %d", code, got.Value, expected)
		}
	}
}

// TestW63CSMetricsRecomputedFromRealTickets is the reconciliation evidence
// requested by the phase-3 handoff: it recomputes the four CS metrics directly
// from the real support.tickets / ticket_events tables using the frozen W0
// contract formulas, then asserts the ETL→ADS values match. No expected value
// is hard-coded — the two independent query paths must agree, so a drift in
// either the DWD mapping (etl.go) or the ADS aggregation (metrics.go) is caught.
func TestW63CSMetricsRecomputedFromRealTickets(t *testing.T) {
	env := setupW63(t)
	w63RunETL(t, env, W63LayerODS, W63LayerDWD, W63LayerDWS)

	ctx := context.Background()
	day := w63Date(t, w63TestDay).UTC().Format("2006-01-02")
	tickets := env.q(env.schemas.support, "tickets")
	events := env.q(env.schemas.support, "ticket_events")

	// Independent recompute straight from the source tables. The decision is
	// the latest dispute_decision event result, mirroring the DWD mapping.
	var all, disputes, upheld, slaMet int64
	var handleHours float64
	row := env.pool.QueryRow(ctx, fmt.Sprintf(`
		WITH base AS (
		  SELECT t.id, t.type, t.created_at, t.resolved_at, t.first_response_at,
		         t.sla_first_response_at,
		         (SELECT te.meta->>'result' FROM %[2]s te
		          WHERE te.ticket_id=t.id AND te.event_type='dispute_decision'
		          ORDER BY te.created_at DESC, te.id DESC LIMIT 1) AS decision
		  FROM %[1]s t
		  WHERE t.tenant_id=$1 AND t.created_at >= $2::date AND t.created_at < ($2::date + 1)
		)
		SELECT COUNT(*),
		       COUNT(*) FILTER (WHERE type='dispute'),
		       COUNT(*) FILTER (WHERE type='dispute' AND decision='upheld'),
		       COUNT(*) FILTER (WHERE first_response_at IS NOT NULL AND sla_first_response_at IS NOT NULL
		                          AND first_response_at <= sla_first_response_at),
		       COALESCE(AVG(EXTRACT(EPOCH FROM (resolved_at-created_at))/3600)
		                FILTER (WHERE type='dispute' AND resolved_at IS NOT NULL), 0)
		FROM base`, tickets, events), w63Tenant, day)
	if err := row.Scan(&all, &disputes, &upheld, &slaMet, &handleHours); err != nil {
		t.Fatalf("recompute from real tickets: %v", err)
	}
	if all == 0 || disputes == 0 {
		t.Fatalf("fixture produced no dispute tickets: all=%d disputes=%d", all, disputes)
	}

	want := map[string]int64{
		"cs_dispute_rate": roundRatio(disputes, all),
		"cs_win_rate":     roundRatio(upheld, disputes),
		"cs_sla_rate":     roundRatio(slaMet, all),
		"cs_handle_hours": int64(handleHours * float64(W64RatioScale)),
	}
	values := w63Values(t, env)
	for code, expected := range want {
		got, ok := values[code]
		if !ok {
			t.Fatalf("CS metric %s missing from ADS", code)
		}
		if got.Value != expected {
			t.Errorf("CS metric %s: ADS=%d recomputed-from-tickets=%d (drift)", code, got.Value, expected)
		}
	}
}

// roundRatio mirrors the 1e6 fixed-point rounding in metrics.go.
func roundRatio(num, den int64) int64 {
	if den == 0 {
		return 0
	}
	return int64((float64(num)*float64(W64RatioScale))/float64(den) + 0.5)
}
