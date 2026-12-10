package report

import (
	"context"
	"fmt"
	"strings"
	"time"
)

type w63QualityRule struct {
	ThresholdBp int
	Severity    string
	SLAMinutes  int
}

// RunQualityChecks 执行六维检查并把每条结果落 data_quality_checks。
func (s *W63Store) RunQualityChecks(ctx context.Context, req W63QualityRequest) (*W63QualityReport, error) {
	if req.TenantID == "" {
		return nil, fmt.Errorf("report: tenant_id is required")
	}
	jobID := req.JobID
	if jobID == "" {
		jobID = "w63.quality"
	}
	day := req.Day.UTC().Format(time.DateOnly)
	typeList := req.CheckTypes
	if len(typeList) == 0 {
		typeList = []string{
			W63CheckCompleteness, W63CheckTimeliness, W63CheckConsistency,
			W63CheckAccuracy, W63CheckValidity, W63CheckUniqueness,
		}
	}
	rules, err := s.qualityRules(ctx, req.TenantID)
	if err != nil {
		return nil, err
	}
	report := &W63QualityReport{TenantID: req.TenantID, Day: day, Currency: req.Currency}
	for _, checkType := range typeList {
		var results []W63QualityResult
		switch checkType {
		case W63CheckCompleteness:
			results, err = s.completenessResults(ctx, req.TenantID, day, req.Currency, jobID, "", rules)
		case W63CheckTimeliness:
			results, err = s.timelinessResults(ctx, req.TenantID, day, req.Currency, jobID, rules)
		case W63CheckConsistency:
			results, err = s.consistencyResults(ctx, req.TenantID, day, req.Currency, jobID, rules)
		case W63CheckAccuracy:
			results, err = s.accuracyResults(ctx, req.TenantID, day, req.Currency, jobID)
		case W63CheckValidity:
			results, err = s.validityResults(ctx, req.TenantID, day, req.Currency, jobID)
		case W63CheckUniqueness:
			results, err = s.uniquenessResults(ctx, req.TenantID, day, req.Currency, jobID)
		default:
			err = fmt.Errorf("report: unknown quality check %q", checkType)
		}
		if err != nil {
			return nil, err
		}
		report.Results = append(report.Results, results...)
	}
	if err := s.persistQualityResults(ctx, report.Results); err != nil {
		return nil, err
	}
	for _, result := range report.Results {
		if !result.Passed && result.Blocking {
			report.Blocked = true
		}
		if result.Alert {
			report.Alerts++
		}
	}
	return report, nil
}

// CheckCompleteness 由 ETL 在层间调用；layer=dwd 校验业务库对账，layer=dws 校验下游分区。
func (s *W63Store) CheckCompleteness(ctx context.Context, tenantID string, day time.Time, currency, layer string) (*W63QualityReport, error) {
	if tenantID == "" {
		return nil, fmt.Errorf("report: tenant_id is required")
	}
	dayStr := day.UTC().Format(time.DateOnly)
	rules, err := s.qualityRules(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	jobID := "w63." + layer
	results, err := s.completenessResults(ctx, tenantID, dayStr, currency, jobID, layer, rules)
	if err != nil {
		return nil, err
	}
	if err := s.persistQualityResults(ctx, results); err != nil {
		return nil, err
	}
	report := &W63QualityReport{TenantID: tenantID, Day: dayStr, Currency: currency, Results: results}
	for _, result := range results {
		if !result.Passed && result.Blocking {
			report.Blocked = true
		}
		if result.Alert {
			report.Alerts++
		}
	}
	return report, nil
}

func (s *W63Store) qualityRules(ctx context.Context, tenantID string) (map[string]w63QualityRule, error) {
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT check_type,metric,threshold_bp,severity,sla_minutes FROM %s WHERE tenant_id='' OR tenant_id=$1
	`, s.tables.qualityRules), tenantID)
	if err != nil {
		return nil, fmt.Errorf("report: query quality rules: %w", err)
	}
	defer rows.Close()
	rules := make(map[string]w63QualityRule)
	for rows.Next() {
		var checkType, metric, severity string
		var rule w63QualityRule
		if err := rows.Scan(&checkType, &metric, &rule.ThresholdBp, &severity, &rule.SLAMinutes); err != nil {
			return nil, err
		}
		rule.Severity = severity
		rules[checkType+"/"+metric] = rule
	}
	return rules, rows.Err()
}

func lookupRule(rules map[string]w63QualityRule, checkType, metric string) w63QualityRule {
	if rule, ok := rules[checkType+"/"+metric]; ok {
		return rule
	}
	if rule, ok := rules[checkType+"/*"]; ok {
		return rule
	}
	return w63QualityRule{ThresholdBp: 1, Severity: "warn", SLAMinutes: 1440}
}

func w63QualityResult(tenantID, jobID, checkType, metric, expected, actual string, passed, blocking, alert bool) W63QualityResult {
	return W63QualityResult{
		TenantID: tenantID, JobID: jobID, CheckType: checkType, Metric: metric,
		Expected: expected, Actual: actual, Passed: passed, Blocking: blocking,
		Alert: alert, CheckedAt: time.Now().UTC(),
	}
}

func (s *W63Store) persistQualityResults(ctx context.Context, results []W63QualityResult) error {
	if len(results) == 0 {
		return nil
	}
	values := make([]string, 0, len(results))
	args := make([]any, 0, len(results)*10)
	for i, result := range results {
		base := i * 10
		values = append(values, fmt.Sprintf("($%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d)",
			base+1, base+2, base+3, base+4, base+5, base+6, base+7, base+8, base+9, base+10))
		args = append(args, result.TenantID, result.JobID, result.CheckType, result.Metric,
			result.Expected, result.Actual, result.Passed, result.CheckedAt, result.Alert, result.Blocking)
	}
	_, err := s.pool.Exec(ctx, fmt.Sprintf(`
		INSERT INTO %s (tenant_id,job_id,check_type,metric,expected,actual,passed,checked_at,alert,blocking)
		VALUES %s
	`, s.tables.qualityChecks, strings.Join(values, ",")), args...)
	if err != nil {
		return fmt.Errorf("report: persist quality results: %w", err)
	}
	return nil
}

func (s *W63Store) completenessResults(ctx context.Context, tenantID, day, currency, jobID, layer string, rules map[string]w63QualityRule) ([]W63QualityResult, error) {
	_ = rules
	results := make([]W63QualityResult, 0)
	if layer == "" || layer == W63LayerDWD {
		pairs := []struct {
			metric, sourceSQL, dwdSQL string
			args                      []any
		}{
			{
				metric:    "dwd_orders_rows",
				sourceSQL: fmt.Sprintf(`SELECT count(*) FROM %s WHERE tenant_id=$1 AND COALESCE(credited_at,created_at) >= $2::date AND COALESCE(credited_at,created_at) < ($2::date+1) AND ($3='' OR currency=$3)`, s.table(s.cfg.DepositSchema, "deposit_orders")),
				dwdSQL:    fmt.Sprintf(`SELECT count(*) FROM %s WHERE tenant_id=$1 AND kind='deposit' AND occurred_at >= $2::date AND occurred_at < ($2::date+1) AND ($3='' OR currency=$3)`, s.tables.dwdOrders),
			},
			{
				metric:    "dwd_withdrawal_rows",
				sourceSQL: fmt.Sprintf(`SELECT count(*) FROM %s WHERE tenant_id=$1 AND COALESCE(paid_at,created_at) >= $2::date AND COALESCE(paid_at,created_at) < ($2::date+1) AND ($3='' OR currency=$3)`, s.table(s.cfg.WithdrawSchema, "withdrawal_orders")),
				dwdSQL:    fmt.Sprintf(`SELECT count(*) FROM %s WHERE tenant_id=$1 AND kind='withdrawal' AND occurred_at >= $2::date AND occurred_at < ($2::date+1) AND ($3='' OR currency=$3)`, s.tables.dwdOrders),
			},
			{
				metric:    "dwd_bets_rows",
				sourceSQL: fmt.Sprintf(`SELECT count(*) FROM %s WHERE tenant_id=$1 AND status=4 AND settled_at >= $2::date AND settled_at < ($2::date+1) AND ($3='' OR currency=$3)`, s.table(s.cfg.GameSchema, "bets")),
				dwdSQL:    fmt.Sprintf(`SELECT count(*) FROM %s WHERE tenant_id=$1 AND status=4 AND settled_at >= $2::date AND settled_at < ($2::date+1) AND ($3='' OR currency=$3)`, s.tables.dwdBets),
			},
		}
		for _, pair := range pairs {
			var sourceCount, dwdCount int64
			if err := s.pool.QueryRow(ctx, pair.sourceSQL, tenantID, day, currency).Scan(&sourceCount); err != nil {
				return nil, fmt.Errorf("report: completeness source count: %w", err)
			}
			if err := s.pool.QueryRow(ctx, pair.dwdSQL, tenantID, day, currency).Scan(&dwdCount); err != nil {
				return nil, fmt.Errorf("report: completeness DWD count: %w", err)
			}
			results = append(results, w63QualityResult(tenantID, jobID, W63CheckCompleteness, pair.metric,
				fmt.Sprintf("business_rows=%d", sourceCount), fmt.Sprintf("dwd_rows=%d", dwdCount),
				sourceCount == dwdCount, sourceCount != dwdCount, false))
		}
	}
	if layer == "" || layer == W63LayerDWS {
		var dwsRows int
		err := s.pool.QueryRow(ctx, fmt.Sprintf(`
			SELECT count(*) FROM %s WHERE tenant_id=$1 AND day=$2 AND currency=$3 AND dimension='tenant'
		`, s.tables.dwsDaily), tenantID, day, currency).Scan(&dwsRows)
		if err != nil {
			return nil, err
		}
		results = append(results, w63QualityResult(tenantID, jobID, W63CheckCompleteness, "dws_required_metrics",
			fmt.Sprintf("at_least=%d", len(W63RequiredMetrics)), fmt.Sprintf("rows=%d", dwsRows),
			dwsRows >= len(W63RequiredMetrics), dwsRows < len(W63RequiredMetrics), false))
	}
	// 空值率与主键唯一性对所有层都适用。
	var nulls int
	if err := s.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT count(*) FROM %s WHERE tenant_id=$1 AND occurred_at >= $2::date AND occurred_at < ($2::date+1)
		  AND ($3='' OR currency=$3) AND (user_id IS NULL OR currency IS NULL OR amount_minor IS NULL)
	`, s.tables.dwdOrders), tenantID, day, currency).Scan(&nulls); err != nil {
		return nil, err
	}
	results = append(results, w63QualityResult(tenantID, jobID, W63CheckCompleteness, "dwd_orders_nulls", "0", fmt.Sprint(nulls), nulls == 0, nulls > 0, false))
	var dupes int
	if err := s.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT count(*) FROM (
		  SELECT 1 FROM %s WHERE tenant_id=$1 AND day=$2 AND currency=$3
		  GROUP BY tenant_id,day,currency,dimension,dimension_id,metric_code HAVING count(*)>1
		) d
	`, s.tables.dwsDaily), tenantID, day, currency).Scan(&dupes); err != nil {
		return nil, err
	}
	results = append(results, w63QualityResult(tenantID, jobID, W63CheckCompleteness, "dws_pk_unique", "0", fmt.Sprint(dupes), dupes == 0, dupes > 0, false))
	return results, nil
}

func (s *W63Store) timelinessResults(ctx context.Context, tenantID, day, currency, jobID string, rules map[string]w63QualityRule) ([]W63QualityResult, error) {
	rule := lookupRule(rules, W63CheckTimeliness, "dws_partition_freshness")
	var computed *time.Time
	if err := s.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT max(computed_at) FROM %s WHERE tenant_id=$1 AND day=$2 AND currency=$3
	`, s.tables.dwsDaily), tenantID, day, currency).Scan(&computed); err != nil {
		return nil, err
	}
	var lastRun *time.Time
	if err := s.pool.QueryRow(ctx, fmt.Sprintf(`SELECT last_run_at FROM %s WHERE id='w63.dws'`, s.tables.etlJobs)).Scan(&lastRun); err != nil {
		return nil, err
	}
	latest := time.Time{}
	if computed != nil {
		latest = *computed
	}
	if lastRun != nil && lastRun.Before(latest) {
		latest = *lastRun
	}
	if latest.IsZero() {
		latest = time.Unix(0, 0).UTC()
	}
	ageMinutes := int(time.Since(latest).Minutes())
	passed := ageMinutes <= rule.SLAMinutes
	return []W63QualityResult{w63QualityResult(tenantID, jobID, W63CheckTimeliness, "dws_partition_freshness",
		fmt.Sprintf("<=%dm", rule.SLAMinutes), fmt.Sprintf("age=%dm", ageMinutes), passed, false, !passed)}, nil
}

func (s *W63Store) consistencyResults(ctx context.Context, tenantID, day, currency, jobID string, rules map[string]w63QualityRule) ([]W63QualityResult, error) {
	values := make(map[string]int64)
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT metric_code,value FROM %s WHERE tenant_id=$1 AND day=$2 AND currency=$3 AND dimension='tenant' AND dimension_id=$1
	`, s.tables.dwsDaily), tenantID, day, currency)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var code string
		var value int64
		if err := rows.Scan(&code, &value); err != nil {
			rows.Close()
			return nil, err
		}
		values[code] = value
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	results := make([]W63QualityResult, 0)
	ledger := map[string]string{
		"deposit_amount": "deposit", "withdrawal_amount": "withdraw",
		"stake_amount": "bet", "payout_amount": "payout",
	}
	ledgerSQL := fmt.Sprintf(`SELECT COALESCE(SUM(amount_minor),0) FROM %s WHERE tenant_id=$1 AND currency=$3 AND created_at >= $2::date AND created_at < ($2::date+1) AND biz_type=$4`, s.table(s.cfg.LedgerSchema, "ledger_journals"))
	for _, metric := range []string{"deposit_amount", "withdrawal_amount", "stake_amount", "payout_amount"} {
		var actual int64
		if err := s.pool.QueryRow(ctx, ledgerSQL, tenantID, day, currency, ledger[metric]).Scan(&actual); err != nil {
			return nil, err
		}
		results = append(results, w63Compare(tenantID, jobID, metric, values[metric], actual, lookupRule(rules, W63CheckConsistency, metric).ThresholdBp))
	}
	var betSum, payoutSum int64
	if err := s.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT COALESCE(SUM(amount_minor) FILTER (WHERE biz_type='bet'),0),
		       COALESCE(SUM(amount_minor) FILTER (WHERE biz_type='payout'),0)
		FROM %s WHERE tenant_id=$1 AND currency=$3 AND created_at >= $2::date AND created_at < ($2::date+1)
	`, s.table(s.cfg.LedgerSchema, "ledger_journals")), tenantID, day, currency).Scan(&betSum, &payoutSum); err != nil {
		return nil, err
	}
	results = append(results, w63Compare(tenantID, jobID, "ggr", values["ggr"], betSum-payoutSum, lookupRule(rules, W63CheckConsistency, "ggr").ThresholdBp))

	var dwdDeposit, sourceDeposit int64
	if err := s.pool.QueryRow(ctx, fmt.Sprintf(`SELECT COALESCE(SUM(amount_minor),0) FROM %s WHERE tenant_id=$1 AND kind='deposit' AND status=4 AND occurred_at >= $2::date AND occurred_at < ($2::date+1) AND ($3='' OR currency=$3)`, s.tables.dwdOrders), tenantID, day, currency).Scan(&dwdDeposit); err != nil {
		return nil, err
	}
	if err := s.pool.QueryRow(ctx, fmt.Sprintf(`SELECT COALESCE(SUM(credited_minor),0) FROM %s WHERE tenant_id=$1 AND status=4 AND credited_at >= $2::date AND credited_at < ($2::date+1) AND ($3='' OR currency=$3)`, s.table(s.cfg.DepositSchema, "deposit_orders")), tenantID, day, currency).Scan(&sourceDeposit); err != nil {
		return nil, err
	}
	results = append(results, w63Compare(tenantID, jobID, "dwd_deposit_amount", dwdDeposit, sourceDeposit, lookupRule(rules, W63CheckConsistency, "dwd_deposit_amount").ThresholdBp))

	var dwdStake, sourceStake int64
	if err := s.pool.QueryRow(ctx, fmt.Sprintf(`SELECT COALESCE(SUM(stake_minor),0) FROM %s WHERE tenant_id=$1 AND status=4 AND settled_at >= $2::date AND settled_at < ($2::date+1) AND ($3='' OR currency=$3)`, s.tables.dwdBets), tenantID, day, currency).Scan(&dwdStake); err != nil {
		return nil, err
	}
	if err := s.pool.QueryRow(ctx, fmt.Sprintf(`SELECT COALESCE(SUM(total_stake_minor),0) FROM %s WHERE tenant_id=$1 AND status=4 AND settled_at >= $2::date AND settled_at < ($2::date+1) AND ($3='' OR currency=$3)`, s.table(s.cfg.GameSchema, "bets")), tenantID, day, currency).Scan(&sourceStake); err != nil {
		return nil, err
	}
	results = append(results, w63Compare(tenantID, jobID, "dwd_bet_stake", dwdStake, sourceStake, lookupRule(rules, W63CheckConsistency, "dwd_bet_stake").ThresholdBp))
	return results, nil
}

func w63Compare(tenantID, jobID, metric string, expected, actual int64, thresholdBp int) W63QualityResult {
	diff := actual - expected
	if diff < 0 {
		diff = -diff
	}
	limit := w63Abs64(expected) * int64(thresholdBp)
	exceeded := diff*10000 > limit
	if thresholdBp == 0 {
		exceeded = diff != 0
	}
	return w63QualityResult(tenantID, jobID, W63CheckConsistency, metric,
		fmt.Sprintf("dws=%d,threshold_bp=%d", expected, thresholdBp), fmt.Sprintf("ledger_or_source=%d,diff=%d", actual, diff),
		!exceeded, false, exceeded)
}

func w63Abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func (s *W63Store) accuracyResults(ctx context.Context, tenantID, day, currency, jobID string) ([]W63QualityResult, error) {
	var unreviewed int
	if err := s.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT count(*) FROM %s WHERE tenant_id=$1 AND day=$2
		  AND (reviewer IS NULL OR reviewed_at IS NULL OR passed IS NULL)
	`, s.tables.qualitySamples), tenantID, day).Scan(&unreviewed); err != nil {
		return nil, err
	}
	return []W63QualityResult{w63QualityResult(tenantID, jobID, W63CheckAccuracy, "sample_review",
		"unreviewed=0", fmt.Sprintf("unreviewed=%d", unreviewed), unreviewed == 0, false, unreviewed > 0)}, nil
}

func (s *W63Store) validityResults(ctx context.Context, tenantID, day, currency, jobID string) ([]W63QualityResult, error) {
	results := make([]W63QualityResult, 0)
	orderPredicate := `status < 1 OR status > 9 OR amount_minor<=0 OR currency !~ '^[A-Z]{3,8}$'`
	betPredicate := `status<>4 OR stake_minor<=0 OR payout_minor<0 OR min_odds_bp<0`
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	for _, item := range []struct {
		metric, table, tableName, predicate, rowExpr, valueExpr string
	}{
		{metric: "dwd_orders_range", table: s.tables.dwdOrders, tableName: "report_dwd_orders", predicate: orderPredicate, rowExpr: "kind||':'||order_id", valueExpr: "amount_minor::text"},
		{metric: "dwd_bets_range", table: s.tables.dwdBets, tableName: "report_dwd_bets", predicate: betPredicate, rowExpr: "bet_id", valueExpr: "stake_minor::text"},
	} {
		timeColumn := "occurred_at"
		if item.table == s.tables.dwdBets {
			timeColumn = "settled_at"
		}
		rows, err := tx.Query(ctx, fmt.Sprintf(`
			SELECT %s, %s, status::text, currency FROM %s
			WHERE tenant_id=$1 AND %s >= $2::date AND %s < ($2::date+1)
			  AND ($3='' OR currency=$3) AND (%s)
		`, item.rowExpr, item.valueExpr, item.table, timeColumn, timeColumn, item.predicate), tenantID, day, currency)
		if err != nil {
			return nil, err
		}
		type dirtyRow struct{ rowKey, value, status, currency string }
		dirty := make([]dirtyRow, 0)
		for rows.Next() {
			var row dirtyRow
			if err := rows.Scan(&row.rowKey, &row.value, &row.status, &row.currency); err != nil {
				rows.Close()
				return nil, err
			}
			dirty = append(dirty, row)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		for _, row := range dirty {
			if _, err := tx.Exec(ctx, fmt.Sprintf(`
				INSERT INTO %s (tenant_id,day,table_name,row_key,reason,payload)
				VALUES ($1,$2,$3,$4,$5,jsonb_build_object('value',$6::text,'status',$7::text,'currency',$8::text))
				ON CONFLICT (tenant_id,day,table_name,row_key) DO UPDATE SET reason=EXCLUDED.reason, payload=EXCLUDED.payload
			`, s.tables.quarantine), tenantID, day, item.tableName, row.rowKey, "validity_quarantine",
				row.value, row.status, row.currency); err != nil {
				return nil, err
			}
		}
		if len(dirty) > 0 {
			if _, err := tx.Exec(ctx, fmt.Sprintf(`
				DELETE FROM %s WHERE tenant_id=$1 AND %s >= $2::date AND %s < ($2::date+1)
				  AND ($3='' OR currency=$3) AND (%s)
			`, item.table, timeColumn, timeColumn, item.predicate), tenantID, day, currency); err != nil {
				return nil, err
			}
		}
		results = append(results, w63QualityResult(tenantID, jobID, W63CheckValidity, item.metric,
			"invalid_rows=0", fmt.Sprintf("invalid_rows=%d", len(dirty)), len(dirty) == 0, false, len(dirty) > 0))
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return results, nil
}

func (s *W63Store) uniquenessResults(ctx context.Context, tenantID, day, currency, jobID string) ([]W63QualityResult, error) {
	results := make([]W63QualityResult, 0)
	queries := []struct {
		metric, query string
		args          []any
	}{
		{
			metric: "ods_event_id_unique",
			query: fmt.Sprintf(`SELECT count(*) FROM (
				SELECT 1 FROM %s WHERE tenant_id=$1 AND ts_server >= $2::date AND ts_server < ($2::date+1)
				GROUP BY tenant_id,event_id HAVING count(*)>1) d`, s.tables.odsEvents),
			args: []any{tenantID, day},
		},
		{
			metric: "dwd_fact_event_unique",
			query: fmt.Sprintf(`SELECT count(*) FROM (
				SELECT 1 FROM %s WHERE tenant_id=$1 AND day=$2 AND ($3='' OR currency=$3)
				GROUP BY tenant_id,day,currency,fact_code,dimension,dimension_id,event_key HAVING count(*)>1) d`, s.tables.dwdFacts),
			args: []any{tenantID, day, currency},
		},
		{
			metric: "dws_pk_unique",
			query: fmt.Sprintf(`SELECT count(*) FROM (
				SELECT 1 FROM %s WHERE tenant_id=$1 AND day=$2 AND currency=$3
				GROUP BY tenant_id,day,currency,dimension,dimension_id,metric_code HAVING count(*)>1) d`, s.tables.dwsDaily),
			args: []any{tenantID, day, currency},
		},
	}
	for _, item := range queries {
		var dupes int
		if err := s.pool.QueryRow(ctx, item.query, item.args...).Scan(&dupes); err != nil {
			return nil, err
		}
		results = append(results, w63QualityResult(tenantID, jobID, W63CheckUniqueness, item.metric,
			"duplicates=0", fmt.Sprintf("duplicates=%d", dupes), dupes == 0, false, dupes > 0))
	}
	return results, nil
}
