BEGIN;

-- W63 指标治理：唯一 code 仍由 002 的主键保证；tenant_id='' 表示全局字典。
ALTER TABLE metric_definitions
  ADD COLUMN IF NOT EXISTS tenant_id text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS lineage_tables text[] NOT NULL DEFAULT '{}',
  ADD COLUMN IF NOT EXISTS lineage_tasks text[] NOT NULL DEFAULT '{}',
  ADD COLUMN IF NOT EXISTS review_status text NOT NULL DEFAULT 'approved'
    CHECK (review_status IN ('pending','approved','fixture_pending','deprecated')),
  ADD COLUMN IF NOT EXISTS reviewed_by text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS deprecated_at timestamptz,
  ADD COLUMN IF NOT EXISTS retention_until timestamptz;

-- 既有 9 指标补齐血缘与评审人，保持 002 定义与 formula 不变。
UPDATE metric_definitions
   SET lineage_tables = source_tables,
       lineage_tasks = ARRAY['w63.dwd','w63.dws'],
       reviewed_by = 'w09'
 WHERE tenant_id = '' AND cardinality(lineage_tables) = 0;

CREATE TABLE IF NOT EXISTS metric_versions (
  tenant_id      text NOT NULL,
  code           text NOT NULL REFERENCES metric_definitions(code),
  version        int NOT NULL,
  name           text NOT NULL,
  category       text NOT NULL,
  definition     text NOT NULL,
  formula        text NOT NULL,
  source_tables  text[] NOT NULL,
  lineage_tables text[] NOT NULL,
  lineage_tasks  text[] NOT NULL,
  owner          text NOT NULL,
  review_status  text NOT NULL,
  changed_at     timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, code, version)
);

ALTER TABLE report_definitions
  ADD COLUMN IF NOT EXISTS metric_version int NOT NULL DEFAULT 1;

ALTER TABLE report_dwd_orders
  ADD COLUMN IF NOT EXISTS is_first_deposit boolean NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS channel_id text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS fee_minor bigint NOT NULL DEFAULT 0;

ALTER TABLE report_dwd_bets
  ADD COLUMN IF NOT EXISTS excluded_reason text,
  ADD COLUMN IF NOT EXISTS campaign_id text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS min_odds_bp int NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS report_dwd_metric_facts (
  tenant_id    text NOT NULL,
  day          date NOT NULL,
  currency     text NOT NULL,
  fact_code    text NOT NULL CHECK (fact_code IN (
    'bonus_cost','commission_cost','tax_cost','promo_cost','registered_users',
    'd7_cohort_users','d7_retained_users','turnover_target','risk_hit','risk_check',
    'risk_false_positive','promo_claim')),
  dimension    text NOT NULL CHECK (dimension IN ('tenant','user','game','channel','agent','campaign')),
  dimension_id text NOT NULL,
  event_key    text NOT NULL DEFAULT '',
  amount_minor bigint NOT NULL DEFAULT 0,
  count_value  int NOT NULL DEFAULT 0,
  source_table text NOT NULL,
  created_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, day, currency, fact_code, dimension, dimension_id, event_key)
);
CREATE INDEX IF NOT EXISTS report_dwd_metric_facts_lookup
  ON report_dwd_metric_facts (tenant_id, day, currency, fact_code);

-- CS 相关指标按 W0 冻结契约（tickets/ticket_events）建最小 DWD 投影，合流后需对真表复算。
CREATE TABLE IF NOT EXISTS report_dwd_cs_tickets (
  tenant_id            text NOT NULL,
  ticket_id            text NOT NULL,
  ticket_type          text NOT NULL,
  status               smallint NOT NULL,
  priority             smallint NOT NULL,
  assignee_id          text,
  decision             text,
  created_at           timestamptz NOT NULL,
  resolved_at          timestamptz,
  first_response_at    timestamptz,
  sla_first_response_at timestamptz,
  PRIMARY KEY (tenant_id, ticket_id)
);

-- 跨币种折算只供展示层，rate 不参与任何 DWD/DWS/ADS 计算或对账。
CREATE TABLE IF NOT EXISTS report_fx_rates (
  tenant_id     text NOT NULL,
  day           date NOT NULL,
  from_currency text NOT NULL,
  to_currency   text NOT NULL,
  rate          numeric(20,8) NOT NULL CHECK (rate > 0),
  rate_at       timestamptz NOT NULL DEFAULT now(),
  note          text NOT NULL DEFAULT '',
  PRIMARY KEY (tenant_id, day, from_currency, to_currency)
);

ALTER TABLE etl_jobs
  ADD COLUMN IF NOT EXISTS tenant_scope text NOT NULL DEFAULT '';

ALTER TABLE data_quality_checks
  ADD COLUMN IF NOT EXISTS alert boolean NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS blocking boolean NOT NULL DEFAULT false;

CREATE TABLE IF NOT EXISTS report_quality_rules (
  tenant_id   text NOT NULL,
  check_type  text NOT NULL,
  metric      text NOT NULL,
  threshold_bp int NOT NULL DEFAULT 1,
  severity    text NOT NULL CHECK (severity IN ('block','warn','info')),
  sla_minutes int NOT NULL DEFAULT 1440,
  enabled     boolean NOT NULL DEFAULT true,
  PRIMARY KEY (tenant_id, check_type, metric)
);

CREATE TABLE IF NOT EXISTS report_quality_samples (
  tenant_id     text NOT NULL,
  day           date NOT NULL,
  sample_type   text NOT NULL,
  sample_ref    text NOT NULL,
  expected_minor bigint,
  reviewer      text,
  reviewed_at   timestamptz,
  passed        boolean,
  PRIMARY KEY (tenant_id, day, sample_type, sample_ref)
);

CREATE TABLE IF NOT EXISTS report_dq_quarantine (
  tenant_id  text NOT NULL,
  day        date NOT NULL,
  table_name text NOT NULL,
  row_key    text NOT NULL,
  reason     text NOT NULL,
  payload    jsonb NOT NULL DEFAULT '{}'::jsonb,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, day, table_name, row_key)
);

ALTER TABLE report_ads_daily_business
  ADD COLUMN IF NOT EXISTS ggr_mkt_minor bigint NOT NULL DEFAULT 0,
  ADD COLUMN IF NOT EXISTS ngr_minor bigint NOT NULL DEFAULT 0,
  ADD COLUMN IF NOT EXISTS valid_turnover_minor bigint NOT NULL DEFAULT 0,
  ADD COLUMN IF NOT EXISTS metric_version int NOT NULL DEFAULT 1,
  ADD COLUMN IF NOT EXISTS is_estimate boolean NOT NULL DEFAULT false;

INSERT INTO metric_definitions
  (code, name, category, definition, formula, source_tables, owner, version, status, tenant_id, lineage_tables, lineage_tasks, review_status, reviewed_by)
VALUES
  ('valid_turnover','有效投注额','derived','注单结算时冻结归属且不回溯的有效投注；排除和局、撤销和低赔率（<1.01），按币种原币统计不折算。','SUM(stake_minor) FILTER (WHERE status=4 AND excluded_reason IS NULL)',ARRAY['report_dwd_bets','bets','bet_items'],'w63',1,1,'',ARRAY['report_dwd_bets','bets','bet_items'],ARRAY['w63.dwd','w63.dws'],'approved','w63-data+biz'),
  ('ggr_mkt','营销 GGR','derived','营销口径有效投注减同批派彩，仅用于活动/渠道分析；与账务 ggr 严格分离，禁止混用，不折算币种。','SUM(stake_minor-payout_minor) FILTER (WHERE excluded_reason IS NULL AND campaign_id IS NOT NULL AND length(campaign_id)>0)',ARRAY['report_dwd_bets','report_ods_events'],'w63',1,1,'',ARRAY['report_dwd_bets','report_ods_events'],ARRAY['w63.ods','w63.dwd','w63.dws'],'approved','w63-data+biz'),
  ('ngr','净游戏收入 NGR','derived','账务 GGR 减优惠成本、通道佣金和税费；按币种原币计算，不折算。','ggr - bonus_cost - commission_cost - tax_cost',ARRAY['report_dws_daily','report_dwd_metric_facts'],'w63',1,1,'',ARRAY['report_dwd_bets','report_dwd_metric_facts'],ARRAY['w63.dwd','w63.dws'],'approved','w63-data+biz'),
  ('bonus_cost','优惠成本','atomic','活动/返水/彩金等优惠成本，按币种原币累计；不折算。','SUM(amount_minor)',ARRAY['report_dwd_metric_facts'],'w63',1,1,'',ARRAY['report_dwd_metric_facts'],ARRAY['w63.dwd','w63.dws'],'approved','w63-data+biz'),
  ('commission_cost','通道/代理佣金','atomic','通道费与代理佣金合计，按币种原币累计；不折算。','SUM(amount_minor)',ARRAY['report_dwd_metric_facts'],'w63',1,1,'',ARRAY['report_dwd_metric_facts'],ARRAY['w63.dwd','w63.dws'],'approved','w63-data+biz'),
  ('arpu','每活跃用户收入','ratio','NGR 除以当日活跃用户数，放大 1000000 倍存储；按币种原币，不折算。','ngr / active_users * 1000000',ARRAY['report_dws_daily','report_dwd_bets'],'w63',1,1,'',ARRAY['report_dwd_bets','report_dwd_orders'],ARRAY['w63.dwd','w63.dws'],'approved','w63-data+biz'),
  ('arppu','每付费用户收入','ratio','NGR 除以当日有成功充值的付费用户数，放大 1000000 倍存储；按币种原币，不折算。','ngr / paying_users * 1000000',ARRAY['report_dws_daily','report_dwd_orders'],'w63',1,1,'',ARRAY['report_dwd_orders'],ARRAY['w63.dwd','w63.dws'],'approved','w63-data+biz'),
  ('ftd_rate','首充转化率','ratio','当日首充用户数除以新增注册用户数，放大 1000000 倍存储；按币种原币，不折算。','ftd_users / registered_users * 1000000',ARRAY['report_dwd_orders','report_dwd_metric_facts'],'w63',1,1,'',ARRAY['report_dwd_orders','report_dwd_metric_facts'],ARRAY['w63.dwd','w63.dws'],'approved','w63-data+biz'),
  ('redeposit_rate','复充率','ratio','当日成功充值不少于两笔的用户数除以当日首充用户数，放大 1000000 倍存储；按币种原币，不折算。','redeposit_users / ftd_users * 1000000',ARRAY['report_dwd_orders'],'w63',1,1,'',ARRAY['report_dwd_orders'],ARRAY['w63.dwd','w63.dws'],'approved','w63-data+biz'),
  ('retention_d7','七日留存率','ratio','D7 留存用户数除以对应注册队列人数，放大 1000000 倍存储；按币种原币，不折算。','d7_retained_users / d7_cohort_users * 1000000',ARRAY['report_dwd_metric_facts'],'w63',1,1,'',ARRAY['report_dwd_metric_facts'],ARRAY['w63.dwd','w63.dws'],'approved','w63-data+biz'),
  ('turnover_completion','投注额完成率','ratio','有效投注额除以目标投注额，放大 1000000 倍存储；按币种原币，不折算。','valid_turnover / turnover_target * 1000000',ARRAY['report_dwd_bets','report_dwd_metric_facts'],'w63',1,1,'',ARRAY['report_dwd_bets','report_dwd_metric_facts'],ARRAY['w63.dwd','w63.dws'],'approved','w63-data+biz'),
  ('channel_success_rate','充值通道成功率','ratio','成功入账充值笔数除以当日充值尝试笔数，按通道/租户维度，放大 1000000 倍存储；不折算。','deposit_success / deposit_attempts * 1000000',ARRAY['report_dwd_orders'],'w63',1,1,'',ARRAY['report_dwd_orders'],ARRAY['w63.dwd','w63.dws'],'approved','w63-data+biz'),
  ('promo_roi','活动 ROI','ratio','活动营销 GGR 减活动成本再除以活动成本，放大 1000000 倍存储；按币种原币，不折算。','(ggr_mkt - promo_cost) / promo_cost * 1000000',ARRAY['report_dwd_bets','report_dwd_metric_facts'],'w63',1,1,'',ARRAY['report_dwd_bets','report_dwd_metric_facts'],ARRAY['w63.dwd','w63.dws'],'approved','w63-data+biz'),
  ('risk_hit_rate','风控命中率','ratio','风控命中次数除以风控检查次数，放大 1000000 倍存储；不折算币种。','risk_hit / risk_check * 1000000',ARRAY['report_dwd_metric_facts'],'w63',1,1,'',ARRAY['report_dwd_metric_facts'],ARRAY['w63.dwd','w63.dws'],'approved','w63-data+biz'),
  ('risk_false_positive','风控误报率','ratio','风控误报次数除以风控命中次数，放大 1000000 倍存储；不折算币种。','risk_false_positive / risk_hit * 1000000',ARRAY['report_dwd_metric_facts'],'w63',1,1,'',ARRAY['report_dwd_metric_facts'],ARRAY['w63.dwd','w63.dws'],'approved','w63-data+biz'),
  ('cs_dispute_rate','争议率','ratio','按 W0 frozen tickets 契约：争议工单数除以当日工单数；fixture 先写，合流后对真表复算。','dispute_tickets / all_tickets * 1000000',ARRAY['report_dwd_cs_tickets'],'w63',1,1,'',ARRAY['report_dwd_cs_tickets','tickets'],ARRAY['w63.dwd','w63.dws'],'fixture_pending','w63-fixture'),
  ('cs_win_rate','争议胜诉率','ratio','按 W0 frozen ticket_events 契约：裁决 upheld 的争议数除以争议工单数；fixture 先写，合流后对真表复算。','upheld_disputes / dispute_tickets * 1000000',ARRAY['report_dwd_cs_tickets'],'w63',1,1,'',ARRAY['report_dwd_cs_tickets','ticket_events'],ARRAY['w63.dwd','w63.dws'],'fixture_pending','w63-fixture'),
  ('cs_handle_hours','争议平均处理时长','ratio','按 W0 frozen tickets 契约：争议 resolved_at-created_at 的小时均值，放大 1000000 倍存储；fixture 先写。','AVG(resolved_at-created_at)/3600 * 1000000',ARRAY['report_dwd_cs_tickets'],'w63',1,1,'',ARRAY['report_dwd_cs_tickets','tickets'],ARRAY['w63.dwd','w63.dws'],'fixture_pending','w63-fixture'),
  ('cs_sla_rate','工单 SLA 达成率','ratio','按 W0 frozen tickets 契约：首响不晚于 sla_first_response_at 的工单占比，放大 1000000 倍存储；fixture 先写。','sla_met / all_tickets * 1000000',ARRAY['report_dwd_cs_tickets'],'w63',1,1,'',ARRAY['report_dwd_cs_tickets','tickets'],ARRAY['w63.dwd','w63.dws'],'fixture_pending','w63-fixture')
ON CONFLICT (code) DO NOTHING;

INSERT INTO etl_jobs (id,name,layer,schedule,sla_minutes,owner,tenant_scope) VALUES
  ('w63.ods','W63 ODS 标准化','ods','0 * * * *',60,'w63',''),
  ('w63.dwd','W63 DWD 清洗对账','dwd','10 * * * *',120,'w63',''),
  ('w63.dws','W63 DWS 日聚合','dws','0 2 * * *',180,'w63',''),
  ('w63.ads','W63 ADS 刷新','ads','30 2 * * *',240,'w63','')
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, layer=EXCLUDED.layer, schedule=EXCLUDED.schedule,
  sla_minutes=EXCLUDED.sla_minutes, owner=EXCLUDED.owner;

INSERT INTO report_quality_rules (tenant_id,check_type,metric,threshold_bp,severity,sla_minutes) VALUES
  ('','completeness','*',0,'block',0),
  ('','timeliness','dws_partition_freshness',0,'warn',1440),
  ('','consistency','*',1,'warn',0),
  ('','accuracy','sample_review',0,'warn',0),
  ('','validity','*',0,'warn',0),
  ('','uniqueness','*',0,'warn',0)
ON CONFLICT (tenant_id,check_type,metric) DO NOTHING;

COMMIT;
