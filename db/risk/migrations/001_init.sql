BEGIN;

CREATE TABLE risk_rules (
  id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  tenant_id       text NOT NULL CHECK (tenant_id <> ''),
  code            text NOT NULL CHECK (code <> ''),
  rule_type       text NOT NULL CHECK (rule_type IN ('amount_limit', 'velocity', 'blacklist', 'scene_switch')),
  scene           text NOT NULL CHECK (scene IN ('deposit', 'withdraw', 'bet')),
  subject_type    text CHECK (subject_type IN ('user', 'ip', 'device')),
  threshold_minor bigint CHECK (threshold_minor >= 0),
  threshold_count bigint CHECK (threshold_count > 0),
  window_seconds  bigint CHECK (window_seconds > 0),
  match_value     text CHECK (match_value <> ''),
  action          smallint NOT NULL CHECK (action IN (1, 2, 3)),
  score           smallint NOT NULL DEFAULT 0 CHECK (score BETWEEN 0 AND 100),
  enabled         boolean NOT NULL DEFAULT true,
  created_at      timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, code),
  CHECK (
    (rule_type = 'amount_limit'
      AND subject_type IS NULL
      AND threshold_minor IS NOT NULL
      AND threshold_count IS NULL
      AND window_seconds IS NULL
      AND match_value IS NULL)
    OR
    (rule_type = 'velocity'
      AND subject_type = 'user'
      AND threshold_minor IS NULL
      AND threshold_count IS NOT NULL
      AND window_seconds IS NOT NULL
      AND match_value IS NULL)
    OR
    (rule_type = 'blacklist'
      AND subject_type IS NOT NULL
      AND subject_type IN ('user', 'ip', 'device')
      AND threshold_minor IS NULL
      AND threshold_count IS NULL
      AND window_seconds IS NULL
      AND match_value IS NOT NULL)
    OR
    (rule_type = 'scene_switch'
      AND subject_type IS NULL
      AND threshold_minor IS NULL
      AND threshold_count IS NULL
      AND window_seconds IS NULL
      AND match_value = 'closed')
  )
);

CREATE INDEX risk_rules_evaluation_idx ON risk_rules (tenant_id, scene, enabled);

CREATE TABLE risk_events (
  id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  tenant_id    text NOT NULL CHECK (tenant_id <> ''),
  user_id      text NOT NULL CHECK (user_id <> ''),
  ip           text NOT NULL DEFAULT '',
  device_id    text NOT NULL DEFAULT '',
  scene        text NOT NULL CHECK (scene IN ('deposit', 'withdraw', 'bet')),
  amount_minor bigint NOT NULL CHECK (amount_minor > 0),
  currency     text NOT NULL CHECK (currency <> ''),
  occurred_at  timestamptz NOT NULL,
  created_at   timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX risk_events_velocity_idx
  ON risk_events (tenant_id, user_id, scene, currency, occurred_at DESC);

CREATE TABLE risk_decisions (
  id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  tenant_id       text NOT NULL CHECK (tenant_id <> ''),
  user_id         text NOT NULL CHECK (user_id <> ''),
  ip              text NOT NULL DEFAULT '',
  device_id       text NOT NULL DEFAULT '',
  scene           text NOT NULL CHECK (scene IN ('deposit', 'withdraw', 'bet')),
  amount_minor    bigint NOT NULL CHECK (amount_minor > 0),
  currency        text NOT NULL CHECK (currency <> ''),
  score           smallint NOT NULL CHECK (score BETWEEN 0 AND 100),
  action          smallint NOT NULL CHECK (action IN (1, 2, 3)),
  matched_rule_ids bigint[] NOT NULL DEFAULT '{}',
  evaluated_at    timestamptz NOT NULL,
  created_at      timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX risk_decisions_user_time_idx ON risk_decisions (tenant_id, user_id, evaluated_at DESC);
CREATE INDEX risk_decisions_scene_time_idx ON risk_decisions (tenant_id, scene, evaluated_at DESC);

COMMIT;
