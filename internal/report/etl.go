package report

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrW63QualityBlocked 表示完整性检查未通过，下游层不得继续刷新。
var ErrW63QualityBlocked = errors.New("report: W63 completeness check blocked downstream ETL")

var w63LayerOrder = []string{W63LayerODS, W63LayerDWD, W63LayerDWS, W63LayerADS}

func w63NormalizeLayers(layers []string) ([]string, error) {
	if len(layers) == 0 {
		return append([]string{}, w63LayerOrder...), nil
	}
	seen := make(map[string]bool, len(layers))
	for _, layer := range layers {
		valid := false
		for _, allowed := range w63LayerOrder {
			if layer == allowed {
				valid = true
				break
			}
		}
		if !valid {
			return nil, fmt.Errorf("report: unknown ETL layer %q", layer)
		}
		seen[layer] = true
	}
	out := make([]string, 0, len(layers))
	for _, layer := range w63LayerOrder {
		if seen[layer] {
			out = append(out, layer)
		}
	}
	return out, nil
}

// RunETL 按层执行 ODS→DWD→DWS→ADS，支持按层重跑；每步幂等 upsert 并写 etl_jobs。
func (s *W63Store) RunETL(ctx context.Context, req W63ETLRequest) (W63ETLResult, error) {
	if req.TenantID == "" {
		return W63ETLResult{}, fmt.Errorf("report: tenant_id is required")
	}
	layers, err := w63NormalizeLayers(req.Layers)
	if err != nil {
		return W63ETLResult{}, err
	}
	start, _ := s.dayBounds(req.Day)
	result := W63ETLResult{
		TenantID: req.TenantID, Day: start.Format(time.DateOnly), Layers: layers,
		RowsIn: make(map[string]int64), RowsOut: make(map[string]int64),
	}
	for _, layer := range layers {
		running, err := s.recordJob(ctx, layer, W63JobRunning)
		if err != nil {
			return result, err
		}
		_ = running
		in, out, err := s.runETLLayer(ctx, req, layer)
		if err != nil {
			failed, recordErr := s.recordJob(ctx, layer, W63JobFailed)
			if recordErr == nil {
				result.Jobs = append(result.Jobs, failed)
			}
			return result, err
		}
		result.RowsIn[layer] = in
		result.RowsOut[layer] = out
		job, err := s.recordJob(ctx, layer, W63JobSuccess)
		if err != nil {
			return result, err
		}
		result.Jobs = append(result.Jobs, job)
	}
	result.FinishedAt = time.Now().UTC()
	return result, nil
}

func (s *W63Store) runETLLayer(ctx context.Context, req W63ETLRequest, layer string) (int64, int64, error) {
	switch layer {
	case W63LayerODS:
		return s.etlODS(ctx, req)
	case W63LayerDWD:
		return s.etlDWD(ctx, req)
	case W63LayerDWS:
		report, err := s.CheckCompleteness(ctx, req.TenantID, req.Day, req.Currency, W63LayerDWD)
		if err != nil {
			return 0, 0, err
		}
		if report.Blocked {
			return 0, 0, ErrW63QualityBlocked
		}
		return s.etlDWS(ctx, req)
	case W63LayerADS:
		report, err := s.CheckCompleteness(ctx, req.TenantID, req.Day, req.Currency, W63LayerDWS)
		if err != nil {
			return 0, 0, err
		}
		if report.Blocked {
			return 0, 0, ErrW63QualityBlocked
		}
		return s.etlADS(ctx, req)
	default:
		return 0, 0, fmt.Errorf("report: unknown ETL layer %q", layer)
	}
}

func (s *W63Store) etlODS(ctx context.Context, req W63ETLRequest) (int64, int64, error) {
	day := req.Day.UTC().Format(time.DateOnly)
	query := fmt.Sprintf(`
		INSERT INTO %s (tenant_id,day,currency,fact_code,dimension,dimension_id,event_key,amount_minor,count_value,source_table)
		SELECT tenant_id, $2::date, currency, 'promo_claim', 'campaign',
		       COALESCE(NULLIF(attributes->>'campaign_id',''),'unknown'), event_id, 0, 1, 'report_ods_events'
		FROM %s
		WHERE tenant_id=$1 AND event_name='promo_claim'
		  AND ts_server >= $2::date AND ts_server < ($2::date+1)
		  AND ($3='' OR currency=$3)
		ON CONFLICT (tenant_id,day,currency,fact_code,dimension,dimension_id,event_key) DO UPDATE SET
		  count_value=EXCLUDED.count_value, source_table=EXCLUDED.source_table, created_at=now()
	`, s.tables.dwdFacts, s.tables.odsEvents)
	tag, err := s.pool.Exec(ctx, query, req.TenantID, day, req.Currency)
	if err != nil {
		return 0, 0, fmt.Errorf("report: ODS to DWD events: %w", err)
	}
	return tag.RowsAffected(), tag.RowsAffected(), nil
}

func (s *W63Store) etlDWD(ctx context.Context, req W63ETLRequest) (int64, int64, error) {
	start, end := s.dayBounds(req.Day)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("report: begin DWD ETL: %w", err)
	}
	defer tx.Rollback(ctx)
	var total int64

	depositSQL := fmt.Sprintf(`
		INSERT INTO %[1]s (tenant_id,order_id,kind,user_id,currency,amount_minor,status,occurred_at,is_first_deposit,channel_id,fee_minor)
		SELECT tenant_id,id,'deposit',user_id,currency,COALESCE(credited_minor,amount_minor),status,COALESCE(credited_at,created_at),
		       is_first_deposit,channel_id,fee_minor
		FROM %[2]s
		WHERE tenant_id=$1 AND COALESCE(credited_at,created_at) >= $2::date AND COALESCE(credited_at,created_at) < $3::date
		  AND ($4='' OR currency=$4)
		ON CONFLICT (tenant_id,kind,order_id) DO UPDATE SET
		  user_id=EXCLUDED.user_id, currency=EXCLUDED.currency, amount_minor=EXCLUDED.amount_minor,
		  status=EXCLUDED.status, occurred_at=EXCLUDED.occurred_at, is_first_deposit=EXCLUDED.is_first_deposit,
		  channel_id=EXCLUDED.channel_id, fee_minor=EXCLUDED.fee_minor
	`, s.tables.dwdOrders, s.table(s.cfg.DepositSchema, "deposit_orders"))
	tag, err := tx.Exec(ctx, depositSQL, req.TenantID, start, end, req.Currency)
	if err != nil {
		return 0, 0, fmt.Errorf("report: DWD deposits: %w", err)
	}
	total += tag.RowsAffected()

	withdrawSQL := fmt.Sprintf(`
		INSERT INTO %[1]s (tenant_id,order_id,kind,user_id,currency,amount_minor,status,occurred_at,is_first_deposit,channel_id,fee_minor)
		SELECT tenant_id,id,'withdrawal',user_id,currency,amount_minor,status,COALESCE(paid_at,created_at),false,'',fee_minor
		FROM %[2]s
		WHERE tenant_id=$1 AND COALESCE(paid_at,created_at) >= $2::date AND COALESCE(paid_at,created_at) < $3::date
		  AND ($4='' OR currency=$4)
		ON CONFLICT (tenant_id,kind,order_id) DO UPDATE SET
		  user_id=EXCLUDED.user_id, currency=EXCLUDED.currency, amount_minor=EXCLUDED.amount_minor,
		  status=EXCLUDED.status, occurred_at=EXCLUDED.occurred_at, fee_minor=EXCLUDED.fee_minor
	`, s.tables.dwdOrders, s.table(s.cfg.WithdrawSchema, "withdrawal_orders"))
	tag, err = tx.Exec(ctx, withdrawSQL, req.TenantID, start, end, req.Currency)
	if err != nil {
		return 0, 0, fmt.Errorf("report: DWD withdrawals: %w", err)
	}
	total += tag.RowsAffected()

	const oddsExpr = `COALESCE((SELECT min(NULLIF(trim(both '"' from v::text),'')::numeric)
		FROM jsonb_each(b.odds_snapshot) AS e(k,v)
		WHERE jsonb_typeof(v) IN ('number','string')
		  AND trim(both '"' from v::text) ~ '^[0-9]+(\.[0-9]+)?$'),0)`
	betSQL := fmt.Sprintf(`
		WITH source_bets AS (
		  SELECT b.*, %[2]s AS min_odds FROM %[3]s b
		  WHERE b.tenant_id=$1 AND b.status=4 AND b.settled_at >= $2::date AND b.settled_at < $3::date
		    AND ($4='' OR b.currency=$4)
		)
		INSERT INTO %[1]s (tenant_id,bet_id,user_id,game_id,currency,stake_minor,payout_minor,status,placed_at,settled_at,
		                   excluded_reason,campaign_id,min_odds_bp)
		SELECT tenant_id,id,user_id,game_id,currency,total_stake_minor,COALESCE(total_payout_minor,0),status,placed_at,settled_at,
		       CASE WHEN EXISTS (SELECT 1 FROM %[4]s i WHERE i.bet_id=source_bets.id AND i.status IN (4,5)) THEN 'item_void_or_draw'
		            WHEN COALESCE(total_payout_minor,0) = total_stake_minor THEN 'draw_or_push'
		            WHEN min_odds < 1.01 THEN 'low_odds'
		            ELSE NULL END,
		       COALESCE(odds_snapshot->>'campaign_id',''), ROUND(min_odds*100)::int
		FROM source_bets
		ON CONFLICT (tenant_id,bet_id) DO UPDATE SET
		  user_id=EXCLUDED.user_id, game_id=EXCLUDED.game_id, currency=EXCLUDED.currency,
		  stake_minor=EXCLUDED.stake_minor, payout_minor=EXCLUDED.payout_minor, status=EXCLUDED.status,
		  placed_at=EXCLUDED.placed_at, settled_at=EXCLUDED.settled_at, excluded_reason=EXCLUDED.excluded_reason,
		  campaign_id=EXCLUDED.campaign_id, min_odds_bp=EXCLUDED.min_odds_bp
	`, s.tables.dwdBets, oddsExpr, s.table(s.cfg.GameSchema, "bets"), s.table(s.cfg.GameSchema, "bet_items"))
	tag, err = tx.Exec(ctx, betSQL, req.TenantID, start, end, req.Currency)
	if err != nil {
		return 0, 0, fmt.Errorf("report: DWD bets: %w", err)
	}
	total += tag.RowsAffected()

	csSQL := fmt.Sprintf(`
		INSERT INTO %[1]s (tenant_id,ticket_id,ticket_type,status,priority,assignee_id,decision,created_at,resolved_at,first_response_at,sla_first_response_at)
		SELECT t.tenant_id,t.id,t.type,t.status,t.priority,t.assignee_id,
		       COALESCE((SELECT te.meta->>'result' FROM %[3]s te
		                 WHERE te.ticket_id=t.id AND te.event_type='dispute_decision'
		                 ORDER BY te.created_at DESC, te.id DESC LIMIT 1),''),
		       t.created_at,t.resolved_at,t.first_response_at,t.sla_first_response_at
		FROM %[2]s t
		WHERE t.tenant_id=$1 AND t.created_at >= $2::date AND t.created_at < $3::date
		ON CONFLICT (tenant_id,ticket_id) DO UPDATE SET
		  ticket_type=EXCLUDED.ticket_type, status=EXCLUDED.status, priority=EXCLUDED.priority,
		  assignee_id=EXCLUDED.assignee_id, decision=EXCLUDED.decision, created_at=EXCLUDED.created_at,
		  resolved_at=EXCLUDED.resolved_at, first_response_at=EXCLUDED.first_response_at,
		  sla_first_response_at=EXCLUDED.sla_first_response_at
	`, s.tables.dwdCS, s.table(s.cfg.SupportSchema, "tickets"), s.table(s.cfg.SupportSchema, "ticket_events"))
	tag, err = tx.Exec(ctx, csSQL, req.TenantID, start, end)
	if err != nil {
		return 0, 0, fmt.Errorf("report: DWD CS tickets: %w", err)
	}
	total += tag.RowsAffected()

	if err := tx.Commit(ctx); err != nil {
		return 0, 0, fmt.Errorf("report: commit DWD ETL: %w", err)
	}
	return total, total, nil
}

func (s *W63Store) etlCurrencies(ctx context.Context, req W63ETLRequest) ([]string, error) {
	if req.Currency != "" {
		return []string{req.Currency}, nil
	}
	day := req.Day.UTC().Format(time.DateOnly)
	query := fmt.Sprintf(`
		SELECT currency FROM %[1]s WHERE tenant_id=$1 AND occurred_at >= $2::date AND occurred_at < ($2::date+1)
		UNION SELECT currency FROM %[2]s WHERE tenant_id=$1 AND settled_at >= $2::date AND settled_at < ($2::date+1)
		UNION SELECT currency FROM %[3]s WHERE tenant_id=$1 AND day=$2::date
		ORDER BY 1
	`, s.tables.dwdOrders, s.tables.dwdBets, s.tables.dwdFacts)
	rows, err := s.pool.Query(ctx, query, req.TenantID, day)
	if err != nil {
		return nil, fmt.Errorf("report: resolve ETL currencies: %w", err)
	}
	defer rows.Close()
	currencies := make([]string, 0)
	for rows.Next() {
		var currency string
		if err := rows.Scan(&currency); err != nil {
			return nil, err
		}
		currencies = append(currencies, currency)
	}
	return currencies, rows.Err()
}

func (s *W63Store) etlDWS(ctx context.Context, req W63ETLRequest) (int64, int64, error) {
	currencies, err := s.etlCurrencies(ctx, req)
	if err != nil {
		return 0, 0, err
	}
	var total int64
	for _, currency := range currencies {
		values, err := s.ComputeMetricValues(ctx, req.TenantID, req.Day, currency)
		if err != nil {
			return 0, 0, err
		}
		day := req.Day.UTC().Format(time.DateOnly)
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return 0, 0, err
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE tenant_id=$1 AND day=$2 AND currency=$3`, s.tables.dwsDaily), req.TenantID, day, currency); err != nil {
			tx.Rollback(ctx)
			return 0, 0, fmt.Errorf("report: reset DWS partition: %w", err)
		}
		insert := fmt.Sprintf(`
			INSERT INTO %s (tenant_id,day,currency,dimension,dimension_id,metric_code,value,computed_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
			ON CONFLICT (tenant_id,day,currency,dimension,dimension_id,metric_code) DO UPDATE SET
			  value=EXCLUDED.value, computed_at=EXCLUDED.computed_at
		`, s.tables.dwsDaily)
		for _, value := range values {
			if _, err := tx.Exec(ctx, insert, value.TenantID, value.Day, value.Currency, value.Dimension,
				value.DimensionID, value.MetricCode, value.Value, value.ComputedAt); err != nil {
				tx.Rollback(ctx)
				return 0, 0, fmt.Errorf("report: upsert DWS value: %w", err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return 0, 0, err
		}
		total += int64(len(values))
	}
	return total, total, nil
}

func (s *W63Store) etlADS(ctx context.Context, req W63ETLRequest) (int64, int64, error) {
	currencies, err := s.etlCurrencies(ctx, req)
	if err != nil {
		return 0, 0, err
	}
	day := req.Day.UTC().Format(time.DateOnly)
	var total int64
	for _, currency := range currencies {
		rows, err := s.pool.Query(ctx, fmt.Sprintf(`
			SELECT metric_code,value FROM %s
			WHERE tenant_id=$1 AND day=$2 AND currency=$3 AND dimension='tenant'
		`, s.tables.dwsDaily), req.TenantID, day, currency)
		if err != nil {
			return 0, 0, err
		}
		values := make(map[string]int64)
		for rows.Next() {
			var code string
			var value int64
			if err := rows.Scan(&code, &value); err != nil {
				rows.Close()
				return 0, 0, err
			}
			values[code] = value
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return 0, 0, err
		}
		rows.Close()
		_, err = s.pool.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %s (tenant_id,day,currency,deposit_minor,withdrawal_minor,stake_minor,payout_minor,
			                ggr_minor,ggr_mkt_minor,ngr_minor,valid_turnover_minor,active_users,metric_version,is_estimate,data_updated_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,1,false,now())
			ON CONFLICT (tenant_id,day,currency) DO UPDATE SET
			  deposit_minor=EXCLUDED.deposit_minor, withdrawal_minor=EXCLUDED.withdrawal_minor,
			  stake_minor=EXCLUDED.stake_minor, payout_minor=EXCLUDED.payout_minor,
			  ggr_minor=EXCLUDED.ggr_minor, ggr_mkt_minor=EXCLUDED.ggr_mkt_minor,
			  ngr_minor=EXCLUDED.ngr_minor, valid_turnover_minor=EXCLUDED.valid_turnover_minor,
			  active_users=EXCLUDED.active_users, metric_version=EXCLUDED.metric_version,
			  is_estimate=false, data_updated_at=now()
		`, s.tables.adsDaily), req.TenantID, day, currency,
			values["deposit_amount"], values["withdrawal_amount"], values["stake_amount"], values["payout_amount"],
			values["ggr"], values["ggr_mkt"], values["ngr"], values["valid_turnover"], values["arpu"])
		if err != nil {
			return 0, 0, fmt.Errorf("report: upsert ADS daily business: %w", err)
		}
		total++
	}
	return total, total, nil
}

func (s *W63Store) recordJob(ctx context.Context, layer string, status int16) (W63JobRun, error) {
	id := "w63." + layer
	schedule, sla, owner := w63JobMeta(layer)
	_, err := s.pool.Exec(ctx, fmt.Sprintf(`
		INSERT INTO %s (id,name,layer,schedule,last_run_at,last_status,sla_minutes,owner,tenant_scope)
		VALUES ($1,$2,$3,$4,now(),$5,$6,$7,'')
		ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, layer=EXCLUDED.layer, schedule=EXCLUDED.schedule,
		  last_run_at=now(), last_status=EXCLUDED.last_status, sla_minutes=EXCLUDED.sla_minutes, owner=EXCLUDED.owner
	`, s.tables.etlJobs), id, "W63 "+layer+" ETL", layer, schedule, status, sla, owner)
	if err != nil {
		return W63JobRun{}, fmt.Errorf("report: record ETL job: %w", err)
	}
	var job W63JobRun
	if err := s.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT id,name,layer,schedule,last_run_at,last_status,sla_minutes,owner FROM %s WHERE id=$1
	`, s.tables.etlJobs), id).Scan(&job.JobID, &job.Name, &job.Layer, &job.Schedule,
		&job.LastRunAt, &job.LastStatus, &job.SLAMinutes, &job.Owner); err != nil {
		return W63JobRun{}, err
	}
	return job, nil
}

func w63JobMeta(layer string) (string, int, string) {
	switch layer {
	case W63LayerODS:
		return "0 * * * *", 60, "w63"
	case W63LayerDWD:
		return "10 * * * *", 120, "w63"
	case W63LayerDWS:
		return "0 2 * * *", 180, "w63"
	case W63LayerADS:
		return "30 2 * * *", 240, "w63"
	default:
		return "0 2 * * *", 180, "w63"
	}
}
