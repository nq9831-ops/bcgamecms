package report

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func w63MetricScale(code string) int64 {
	switch code {
	case "arpu", "arppu", "ftd_rate", "redeposit_rate", "retention_d7",
		"turnover_completion", "channel_success_rate", "promo_roi",
		"risk_hit_rate", "risk_false_positive", "cs_dispute_rate", "cs_win_rate",
		"cs_handle_hours", "cs_sla_rate":
		return W63RatioScale
	default:
		return W63AmountScale
	}
}

// MetricDictionary 返回全局字典与租户专属定义，按 code 稳定排序。
func (s *W63Store) MetricDictionary(ctx context.Context, tenantID string) ([]W63Metric, error) {
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT tenant_id, code, name, category, definition, formula, source_tables, owner,
		       version, status, lineage_tables, lineage_tasks, review_status, reviewed_by,
		       deprecated_at, retention_until, updated_at
		FROM %s WHERE tenant_id = '' OR tenant_id = $1 ORDER BY code
	`, s.tables.metricDefs), tenantID)
	if err != nil {
		return nil, fmt.Errorf("report: query metric dictionary: %w", err)
	}
	defer rows.Close()
	metrics := make([]W63Metric, 0)
	for rows.Next() {
		var metric W63Metric
		if err := rows.Scan(&metric.TenantID, &metric.Code, &metric.Name, &metric.Category,
			&metric.Definition, &metric.Formula, &metric.SourceTables, &metric.Owner,
			&metric.Version, &metric.Status, &metric.LineageTables, &metric.LineageTasks,
			&metric.ReviewStatus, &metric.ReviewedBy, &metric.DeprecatedAt,
			&metric.RetentionUntil, &metric.UpdatedAt); err != nil {
			return nil, fmt.Errorf("report: scan metric definition: %w", err)
		}
		metrics = append(metrics, metric)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("report: iterate metric dictionary: %w", err)
	}
	return metrics, nil
}

// UpsertMetricDefinition 写入或按版本更新指标定义。口径变更必须升版本，
// 旧版本快照进 metric_versions，引用该指标的报表同步标版本；废弃保留 6 个月。
func (s *W63Store) UpsertMetricDefinition(ctx context.Context, tenantID string, def W63Metric) error {
	if !identifierPattern.MatchString(def.Code) || len(def.Code) > 63 {
		return fmt.Errorf("report: invalid metric code %q", def.Code)
	}
	if def.Version < 1 || def.Owner == "" || def.Definition == "" || def.Formula == "" {
		return fmt.Errorf("report: metric %s missing version/owner/definition/formula", def.Code)
	}
	if len(def.SourceTables) == 0 || len(def.LineageTables) == 0 || len(def.LineageTasks) == 0 {
		return fmt.Errorf("report: metric %s missing source or lineage", def.Code)
	}
	if def.Status == 0 {
		def.Status = W63MetricStatusActive
	}
	if def.Status != W63MetricStatusActive && def.Status != W63MetricStatusDeprecated {
		return fmt.Errorf("report: metric %s invalid status %d", def.Code, def.Status)
	}
	if def.ReviewStatus == "" {
		def.ReviewStatus = W63ReviewApproved
	}
	if def.ReviewStatus == W63ReviewPending && def.Status == W63MetricStatusActive {
		return fmt.Errorf("report: active metric %s must pass review", def.Code)
	}
	if def.ReviewedBy == "" {
		def.ReviewedBy = "w63"
	}
	if strings.TrimSpace(tenantID) == "" {
		return fmt.Errorf("report: tenant_id is required")
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("report: begin metric upsert: %w", err)
	}
	defer tx.Rollback(ctx)

	selectSQL := fmt.Sprintf(`
		SELECT tenant_id, code, name, category, definition, formula, source_tables, owner,
		       version, status, lineage_tables, lineage_tasks, review_status, reviewed_by,
		       deprecated_at, retention_until, updated_at
		FROM %s WHERE code = $1 FOR UPDATE
	`, s.tables.metricDefs)
	var old W63Metric
	err = tx.QueryRow(ctx, selectSQL, def.Code).Scan(&old.TenantID, &old.Code, &old.Name, &old.Category,
		&old.Definition, &old.Formula, &old.SourceTables, &old.Owner, &old.Version, &old.Status,
		&old.LineageTables, &old.LineageTasks, &old.ReviewStatus, &old.ReviewedBy,
		&old.DeprecatedAt, &old.RetentionUntil, &old.UpdatedAt)
	found := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("report: lock metric %s: %w", def.Code, err)
	}
	if found && def.Version < old.Version {
		return fmt.Errorf("report: metric %s version %d is older than current %d", def.Code, def.Version, old.Version)
	}

	var deprecatedAt, retentionUntil *time.Time
	if def.Status == W63MetricStatusDeprecated {
		if found && old.DeprecatedAt != nil {
			deprecatedAt = old.DeprecatedAt
		} else {
			now := time.Now().UTC()
			deprecatedAt = &now
		}
		until := deprecatedAt.AddDate(0, 6, 0)
		retentionUntil = &until
	}

	if found && def.Version > old.Version {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %s (tenant_id,code,version,name,category,definition,formula,source_tables,
			                lineage_tables,lineage_tasks,owner,review_status)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
			ON CONFLICT (tenant_id,code,version) DO NOTHING
		`, s.tables.metricVersions), tenantID, old.Code, old.Version, old.Name, old.Category,
			old.Definition, old.Formula, old.SourceTables, old.LineageTables,
			old.LineageTasks, old.Owner, old.ReviewStatus); err != nil {
			return fmt.Errorf("report: archive metric version: %w", err)
		}
	}

	upsertSQL := fmt.Sprintf(`
		INSERT INTO %s (tenant_id,code,name,category,definition,formula,source_tables,owner,version,status,
		                lineage_tables,lineage_tasks,review_status,reviewed_by,deprecated_at,retention_until)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)
		ON CONFLICT (code) DO UPDATE SET
		  name=EXCLUDED.name, category=EXCLUDED.category, definition=EXCLUDED.definition,
		  formula=EXCLUDED.formula, source_tables=EXCLUDED.source_tables, owner=EXCLUDED.owner,
		  version=EXCLUDED.version, status=EXCLUDED.status, lineage_tables=EXCLUDED.lineage_tables,
		  lineage_tasks=EXCLUDED.lineage_tasks, review_status=EXCLUDED.review_status,
		  reviewed_by=EXCLUDED.reviewed_by, deprecated_at=EXCLUDED.deprecated_at,
		  retention_until=EXCLUDED.retention_until, updated_at=now()
	`, s.tables.metricDefs)
	scope := tenantID
	if found {
		scope = old.TenantID
	}
	if _, err := tx.Exec(ctx, upsertSQL, scope, def.Code, def.Name, def.Category, def.Definition,
		def.Formula, def.SourceTables, def.Owner, def.Version, def.Status, def.LineageTables,
		def.LineageTasks, def.ReviewStatus, def.ReviewedBy, deprecatedAt, retentionUntil); err != nil {
		return fmt.Errorf("report: upsert metric %s: %w", def.Code, err)
	}
	if found && def.Version > old.Version {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET metric_version=$1 WHERE tenant_id=$2 AND $3 = ANY(metrics)`, s.tables.reportDefs), def.Version, tenantID, def.Code); err != nil {
			return fmt.Errorf("report: mark report metric version: %w", err)
		}
	}
	return tx.Commit(ctx)
}

// UpsertMetricFacts 以 event_key 幂等写入 DWD 原子事实。
func (s *W63Store) UpsertMetricFacts(ctx context.Context, facts []W63MetricFact) error {
	if len(facts) == 0 {
		return nil
	}
	args := make([]any, 0, len(facts)*10)
	values := make([]string, 0, len(facts))
	for i, fact := range facts {
		if strings.TrimSpace(fact.TenantID) == "" || strings.TrimSpace(fact.Currency) == "" ||
			fact.FactCode == "" || fact.Dimension == "" || fact.DimensionID == "" {
			return fmt.Errorf("report: metric fact %d missing required field", i)
		}
		base := i * 10
		values = append(values, fmt.Sprintf("($%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d)",
			base+1, base+2, base+3, base+4, base+5, base+6, base+7, base+8, base+9, base+10))
		source := fact.SourceTable
		if source == "" {
			source = "fixture"
		}
		args = append(args, fact.TenantID, fact.Day.UTC().Format(time.DateOnly), fact.Currency,
			fact.FactCode, fact.Dimension, fact.DimensionID, fact.EventKey, fact.AmountMinor, fact.Count, source)
	}
	_, err := s.pool.Exec(ctx, fmt.Sprintf(`
		INSERT INTO %s (tenant_id,day,currency,fact_code,dimension,dimension_id,event_key,amount_minor,count_value,source_table)
		VALUES %s
		ON CONFLICT (tenant_id,day,currency,fact_code,dimension,dimension_id,event_key) DO UPDATE SET
		  amount_minor=EXCLUDED.amount_minor, count_value=EXCLUDED.count_value,
		  source_table=EXCLUDED.source_table, created_at=now()
	`, s.tables.dwdFacts, strings.Join(values, ",")), args...)
	if err != nil {
		return fmt.Errorf("report: upsert metric facts: %w", err)
	}
	return nil
}

// MetricValues 读取 DWS 中已落库的指标值。
func (s *W63Store) MetricValues(ctx context.Context, tenantID string, day time.Time, currency string) ([]W63MetricValue, error) {
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT tenant_id,day::text,currency,dimension,dimension_id,metric_code,value,computed_at
		FROM %s WHERE tenant_id=$1 AND day=$2 AND currency=$3
		ORDER BY metric_code,dimension,dimension_id
	`, s.tables.dwsDaily), tenantID, day.UTC().Format(time.DateOnly), currency)
	if err != nil {
		return nil, fmt.Errorf("report: query metric values: %w", err)
	}
	defer rows.Close()
	values := make([]W63MetricValue, 0)
	for rows.Next() {
		var value W63MetricValue
		if err := rows.Scan(&value.TenantID, &value.Day, &value.Currency, &value.Dimension,
			&value.DimensionID, &value.MetricCode, &value.Value, &value.ComputedAt); err != nil {
			return nil, fmt.Errorf("report: scan metric value: %w", err)
		}
		value.Scale = w63MetricScale(value.MetricCode)
		value.Estimated = false
		values = append(values, value)
	}
	return values, rows.Err()
}

// ComputeMetricValues 仅从 DWD 事实重算全部指标，不读 ADS、不读汇率、不写库。
func (s *W63Store) ComputeMetricValues(ctx context.Context, tenantID string, day time.Time, currency string) ([]W63MetricValue, error) {
	query := fmt.Sprintf(`
		WITH orders AS (
		  SELECT * FROM %[1]s
		  WHERE tenant_id=$1 AND currency=$3 AND occurred_at >= $2::date AND occurred_at < ($2::date + 1)
		),
		bets AS (
		  SELECT * FROM %[2]s
		  WHERE tenant_id=$1 AND currency=$3 AND status=4 AND settled_at >= $2::date AND settled_at < ($2::date + 1)
		),
		facts AS (
		  SELECT * FROM %[3]s
		  WHERE tenant_id=$1 AND currency=$3 AND day=$2::date AND dimension='tenant' AND dimension_id=$1
		),
		cs AS (
		  SELECT * FROM %[4]s
		  WHERE tenant_id=$1 AND created_at >= $2::date AND created_at < ($2::date + 1)
		),
		agg AS (
		  SELECT COALESCE(SUM(stake_minor),0) stake_amount,
		         COALESCE(SUM(payout_minor),0) payout_amount,
		         COALESCE(SUM(stake_minor) FILTER (WHERE excluded_reason IS NULL),0) valid_turnover,
		         COALESCE(SUM(stake_minor-payout_minor) FILTER (WHERE excluded_reason IS NULL AND length(campaign_id)>0),0) ggr_mkt,
		         COUNT(DISTINCT user_id) active_users
		  FROM bets
		),
		ord_agg AS (
		  SELECT COALESCE(SUM(amount_minor) FILTER (WHERE kind='deposit' AND status=4),0) deposit_amount,
		         COALESCE(SUM(amount_minor) FILTER (WHERE kind='withdrawal' AND status=5),0) withdrawal_amount,
		         COUNT(*) FILTER (WHERE kind='deposit') deposit_attempts,
		         COUNT(*) FILTER (WHERE kind='deposit' AND status=4) deposit_success,
		         COUNT(DISTINCT user_id) FILTER (WHERE kind='deposit' AND status=4 AND is_first_deposit) ftd_users,
		         COUNT(DISTINCT user_id) FILTER (WHERE kind='deposit' AND status=4) paying_users,
		         (SELECT count(*) FROM (SELECT user_id FROM orders WHERE kind='deposit' AND status=4 GROUP BY user_id HAVING count(*)>=2) r) redeposit_users
		  FROM orders
		),
		fact_agg AS (
		  SELECT COALESCE(SUM(amount_minor) FILTER (WHERE fact_code='bonus_cost'),0) bonus_cost,
		         COALESCE(SUM(amount_minor) FILTER (WHERE fact_code='commission_cost'),0) commission_cost,
		         COALESCE(SUM(amount_minor) FILTER (WHERE fact_code='tax_cost'),0) tax_cost,
		         COALESCE(SUM(amount_minor) FILTER (WHERE fact_code='promo_cost'),0) promo_cost,
		         COALESCE(SUM(count_value) FILTER (WHERE fact_code='registered_users'),0) registered_users,
		         COALESCE(SUM(count_value) FILTER (WHERE fact_code='d7_cohort_users'),0) d7_cohort_users,
		         COALESCE(SUM(count_value) FILTER (WHERE fact_code='d7_retained_users'),0) d7_retained_users,
		         COALESCE(SUM(amount_minor) FILTER (WHERE fact_code='turnover_target'),0) turnover_target,
		         COALESCE(SUM(count_value) FILTER (WHERE fact_code='risk_hit'),0) risk_hit,
		         COALESCE(SUM(count_value) FILTER (WHERE fact_code='risk_check'),0) risk_check,
		         COALESCE(SUM(count_value) FILTER (WHERE fact_code='risk_false_positive'),0) risk_false_positive
		  FROM facts
		),
		cs_agg AS (
		  SELECT COUNT(*) all_tickets,
		         COUNT(*) FILTER (WHERE ticket_type='dispute') dispute_tickets,
		         COUNT(*) FILTER (WHERE ticket_type='dispute' AND decision='upheld') upheld_disputes,
		         COUNT(*) FILTER (WHERE first_response_at IS NOT NULL AND sla_first_response_at IS NOT NULL AND first_response_at <= sla_first_response_at) sla_met,
		         COALESCE(AVG(EXTRACT(EPOCH FROM (resolved_at-created_at))/3600) FILTER (WHERE ticket_type='dispute' AND resolved_at IS NOT NULL),0) handle_hours
		  FROM cs
		),
		base AS (
		  SELECT a.*, o.*, f.*, c.*,
		         (a.stake_amount-a.payout_amount) ggr,
		         (a.stake_amount-a.payout_amount-f.bonus_cost-f.commission_cost-f.tax_cost) ngr,
		         (o.deposit_amount-o.withdrawal_amount) net_deposit
		  FROM agg a CROSS JOIN ord_agg o CROSS JOIN fact_agg f CROSS JOIN cs_agg c
		)
		SELECT $1,$2::date::text,$3,'tenant',$1,'deposit_amount',deposit_amount,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'withdrawal_amount',withdrawal_amount,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'stake_amount',stake_amount,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'payout_amount',payout_amount,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'ggr',ggr,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'net_deposit',net_deposit,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'valid_turnover',valid_turnover,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'ggr_mkt',ggr_mkt,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'ngr',ngr,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'bonus_cost',bonus_cost,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'commission_cost',commission_cost,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'arpu',CASE WHEN active_users=0 THEN 0 ELSE ROUND((ngr::numeric*1000000)/active_users)::bigint END,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'arppu',CASE WHEN paying_users=0 THEN 0 ELSE ROUND((ngr::numeric*1000000)/paying_users)::bigint END,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'ftd_rate',CASE WHEN registered_users=0 THEN 0 ELSE ROUND((ftd_users::numeric*1000000)/registered_users)::bigint END,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'redeposit_rate',CASE WHEN ftd_users=0 THEN 0 ELSE ROUND((redeposit_users::numeric*1000000)/ftd_users)::bigint END,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'retention_d7',CASE WHEN d7_cohort_users=0 THEN 0 ELSE ROUND((d7_retained_users::numeric*1000000)/d7_cohort_users)::bigint END,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'turnover_completion',CASE WHEN turnover_target=0 THEN 0 ELSE ROUND((valid_turnover::numeric*1000000)/turnover_target)::bigint END,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'channel_success_rate',CASE WHEN deposit_attempts=0 THEN 0 ELSE ROUND((deposit_success::numeric*1000000)/deposit_attempts)::bigint END,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'promo_roi',CASE WHEN promo_cost=0 THEN 0 ELSE ROUND(((ggr_mkt-promo_cost)::numeric*1000000)/promo_cost)::bigint END,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'risk_hit_rate',CASE WHEN risk_check=0 THEN 0 ELSE ROUND((risk_hit::numeric*1000000)/risk_check)::bigint END,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'risk_false_positive',CASE WHEN risk_hit=0 THEN 0 ELSE ROUND((risk_false_positive::numeric*1000000)/risk_hit)::bigint END,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'cs_dispute_rate',CASE WHEN all_tickets=0 THEN 0 ELSE ROUND((dispute_tickets::numeric*1000000)/all_tickets)::bigint END,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'cs_win_rate',CASE WHEN dispute_tickets=0 THEN 0 ELSE ROUND((upheld_disputes::numeric*1000000)/dispute_tickets)::bigint END,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'cs_handle_hours',ROUND((handle_hours::numeric*1000000))::bigint,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'tenant',$1,'cs_sla_rate',CASE WHEN all_tickets=0 THEN 0 ELSE ROUND((sla_met::numeric*1000000)/all_tickets)::bigint END,now() FROM base
		UNION ALL SELECT $1,$2::date::text,$3,'game',game_id,'valid_turnover',COALESCE(SUM(stake_minor) FILTER (WHERE excluded_reason IS NULL),0),now() FROM bets GROUP BY game_id
		UNION ALL SELECT $1,$2::date::text,$3,'game',game_id,'ggr',COALESCE(SUM(stake_minor-payout_minor),0),now() FROM bets GROUP BY game_id
		UNION ALL SELECT $1,$2::date::text,$3,'game',game_id,'ggr_mkt',COALESCE(SUM(stake_minor-payout_minor) FILTER (WHERE excluded_reason IS NULL AND length(campaign_id)>0),0),now() FROM bets GROUP BY game_id
		UNION ALL SELECT $1,$2::date::text,$3,'user',user_id,'valid_turnover',COALESCE(SUM(stake_minor) FILTER (WHERE excluded_reason IS NULL),0),now() FROM bets GROUP BY user_id
		UNION ALL SELECT $1,$2::date::text,$3,'channel',COALESCE(NULLIF(channel_id,''),'unknown'),'channel_success_rate',
		  CASE WHEN COUNT(*)=0 THEN 0 ELSE ROUND((((COUNT(*) FILTER (WHERE status=4))::numeric)*1000000)/COUNT(*))::bigint END,now()
		  FROM orders WHERE kind='deposit' GROUP BY COALESCE(NULLIF(channel_id,''),'unknown')
		UNION ALL SELECT $1,$2::date::text,$3,'agent',COALESCE(NULLIF(assignee_id,''),'unassigned'),'cs_sla_rate',
		  CASE WHEN COUNT(*)=0 THEN 0 ELSE ROUND((((COUNT(*) FILTER (WHERE first_response_at IS NOT NULL AND sla_first_response_at IS NOT NULL AND first_response_at <= sla_first_response_at))::numeric)*1000000)/COUNT(*))::bigint END,now()
		  FROM cs GROUP BY COALESCE(NULLIF(assignee_id,''),'unassigned')
	`, s.tables.dwdOrders, s.tables.dwdBets, s.tables.dwdFacts, s.tables.dwdCS)
	rows, err := s.pool.Query(ctx, query, tenantID, day.UTC().Format(time.DateOnly), currency)
	if err != nil {
		return nil, fmt.Errorf("report: compute metric values: %w", err)
	}
	defer rows.Close()
	values := make([]W63MetricValue, 0)
	for rows.Next() {
		var value W63MetricValue
		if err := rows.Scan(&value.TenantID, &value.Day, &value.Currency, &value.Dimension,
			&value.DimensionID, &value.MetricCode, &value.Value, &value.ComputedAt); err != nil {
			return nil, fmt.Errorf("report: scan computed metric: %w", err)
		}
		value.Scale = w63MetricScale(value.MetricCode)
		values = append(values, value)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("report: iterate computed metrics: %w", err)
	}
	return values, nil
}

// UpsertFXRate 只登记展示层汇率，任何 ETL/对账路径不得读取。
func (s *W63Store) UpsertFXRate(ctx context.Context, tenantID string, day time.Time, fromCurrency, toCurrency, rate, note string) error {
	if strings.TrimSpace(tenantID) == "" || fromCurrency == "" || toCurrency == "" {
		return fmt.Errorf("report: fx rate scope is required")
	}
	parsed, ok := new(big.Rat).SetString(rate)
	if !ok || parsed.Sign() <= 0 {
		return fmt.Errorf("report: invalid fx rate %q", rate)
	}
	_, err := s.pool.Exec(ctx, fmt.Sprintf(`
		INSERT INTO %s (tenant_id,day,from_currency,to_currency,rate,note)
		VALUES ($1,$2,$3,$4,$5,$6)
		ON CONFLICT (tenant_id,day,from_currency,to_currency) DO UPDATE SET
		  rate=EXCLUDED.rate, rate_at=now(), note=EXCLUDED.note
	`, s.tables.fxRates), tenantID, day.UTC().Format(time.DateOnly), fromCurrency, toCurrency, rate, note)
	if err != nil {
		return fmt.Errorf("report: upsert fx rate: %w", err)
	}
	return nil
}

// DisplayAmount 按展示汇率折算并明确标估算；结果不写库、不进入对账。
func (s *W63Store) DisplayAmount(ctx context.Context, tenantID string, day time.Time, fromCurrency, toCurrency string, amountMinor int64) (W63DisplayAmount, error) {
	var rate, note string
	var rateAt time.Time
	err := s.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT rate::text, note, rate_at FROM %s
		WHERE tenant_id=$1 AND day=$2 AND from_currency=$3 AND to_currency=$4
	`, s.tables.fxRates), tenantID, day.UTC().Format(time.DateOnly), fromCurrency, toCurrency).Scan(&rate, &note, &rateAt)
	if err != nil {
		return W63DisplayAmount{}, fmt.Errorf("report: load display fx rate: %w", err)
	}
	parsed, ok := new(big.Rat).SetString(rate)
	if !ok || parsed.Sign() <= 0 {
		return W63DisplayAmount{}, fmt.Errorf("report: invalid stored fx rate %q", rate)
	}
	converted, err := w63ScaleMinor(amountMinor, parsed, w63CurrencyScale(fromCurrency), w63CurrencyScale(toCurrency))
	if err != nil {
		return W63DisplayAmount{}, err
	}
	if !strings.Contains(note, "估算") {
		note = "展示层估算，不参与对账"
	}
	return W63DisplayAmount{
		ValueMinor: converted, FromCurrency: fromCurrency, ToCurrency: toCurrency,
		Rate: rate, Estimated: true, Note: note, ConvertedAt: rateAt,
	}, nil
}

func w63CurrencyScale(currency string) int {
	switch currency {
	case "USDT":
		return 6
	default:
		return 2
	}
}

func w63ScaleMinor(amount int64, rate *big.Rat, fromScale, toScale int) (int64, error) {
	exp := toScale - fromScale
	if exp < -12 || exp > 12 {
		return 0, fmt.Errorf("report: unsupported currency scale delta %d", exp)
	}
	value := new(big.Rat).Mul(new(big.Rat).SetInt64(amount), rate)
	factor := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(absW63(exp))), nil)
	if exp >= 0 {
		value.Mul(value, new(big.Rat).SetInt(factor))
	} else {
		value.Quo(value, new(big.Rat).SetInt(factor))
	}
	quotient, remainder := new(big.Int).QuoRem(value.Num(), value.Denom(), new(big.Int))
	twice := new(big.Int).Abs(remainder).Mul(new(big.Int).Abs(remainder), big.NewInt(2))
	if twice.Cmp(value.Denom()) >= 0 {
		if quotient.Sign() < 0 {
			quotient.Sub(quotient, big.NewInt(1))
		} else {
			quotient.Add(quotient, big.NewInt(1))
		}
	}
	if !quotient.IsInt64() {
		return 0, fmt.Errorf("report: converted amount overflows int64")
	}
	return quotient.Int64(), nil
}

func absW63(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
