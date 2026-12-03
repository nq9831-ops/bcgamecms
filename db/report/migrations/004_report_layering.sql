BEGIN;

CREATE TABLE report_definitions (
  id         text PRIMARY KEY,
  tenant_id  text NOT NULL,
  code       text NOT NULL,
  name       text NOT NULL,
  metrics    text[] NOT NULL,
  dimensions text[] NOT NULL,
  filters    jsonb,
  schedule   text,
  owner      text NOT NULL,
  status     smallint NOT NULL,
  UNIQUE (tenant_id, code)
);

CREATE TABLE etl_jobs (
  id           text PRIMARY KEY,
  name         text NOT NULL,
  layer        text NOT NULL CHECK (layer IN ('ods','dwd','dws','ads')),
  schedule     text NOT NULL,
  last_run_at  timestamptz,
  last_status  smallint,
  sla_minutes  int,
  owner        text
);

CREATE TABLE data_quality_checks (
  id         bigserial PRIMARY KEY,
  tenant_id  text NOT NULL,
  job_id     text NOT NULL,
  check_type text NOT NULL,
  metric     text,
  expected   text,
  actual     text,
  passed     boolean NOT NULL,
  checked_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX data_quality_checks_job_idx ON data_quality_checks (tenant_id, job_id, checked_at DESC);

CREATE TABLE report_dwd_orders (
  tenant_id   text NOT NULL,
  order_id    text NOT NULL,
  kind        text NOT NULL CHECK (kind IN ('deposit','withdrawal')),
  user_id     text NOT NULL,
  currency    text NOT NULL,
  amount_minor bigint NOT NULL,
  status      smallint NOT NULL,
  occurred_at timestamptz NOT NULL,
  PRIMARY KEY (tenant_id, kind, order_id)
);

CREATE TABLE report_dwd_bets (
  tenant_id     text NOT NULL,
  bet_id        text NOT NULL,
  user_id       text NOT NULL,
  game_id       text NOT NULL,
  currency      text NOT NULL,
  stake_minor   bigint NOT NULL,
  payout_minor  bigint NOT NULL DEFAULT 0,
  status        smallint NOT NULL,
  placed_at     timestamptz NOT NULL,
  settled_at    timestamptz,
  PRIMARY KEY (tenant_id, bet_id)
);

CREATE TABLE report_dws_daily (
  tenant_id    text NOT NULL,
  day          date NOT NULL,
  currency     text NOT NULL,
  dimension    text NOT NULL,
  dimension_id text NOT NULL,
  metric_code  text NOT NULL,
  value        bigint NOT NULL,
  computed_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, day, currency, dimension, dimension_id, metric_code)
);

CREATE TABLE report_ads_daily_business (
  tenant_id      text NOT NULL,
  day            date NOT NULL,
  currency       text NOT NULL,
  deposit_minor  bigint NOT NULL DEFAULT 0,
  withdrawal_minor bigint NOT NULL DEFAULT 0,
  stake_minor    bigint NOT NULL DEFAULT 0,
  payout_minor   bigint NOT NULL DEFAULT 0,
  ggr_minor      bigint NOT NULL DEFAULT 0,
  active_users   int NOT NULL DEFAULT 0,
  data_updated_at timestamptz NOT NULL DEFAULT now(),
  version        int NOT NULL DEFAULT 1,
  PRIMARY KEY (tenant_id, day, currency)
);

COMMIT;
