-- 001_init.sql — 负责任博彩（CMP-020~028）核心表
-- 单一事实来源：docs/superpowers/specs/2026-12-01-responsible-gambling-design.md §3.1
-- 模块独立 schema：由连接 search_path 决定，本迁移不硬编码 schema。
-- 金额均为整数最小单位；所有时间戳为 UTC（timestamptz）。

BEGIN;

CREATE TABLE rg_limit_settings (
  tenant_id  text NOT NULL,
  user_id    text NOT NULL,
  currency   text NOT NULL,
  kind       smallint NOT NULL CHECK (kind IN (1,2,3,4,5)),
  period     smallint NOT NULL CHECK (period IN (1,2,3,4)),
  value      bigint NOT NULL CHECK (value >= 0),
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, user_id, currency, kind, period),
  CHECK ((kind IN (1,2,3) AND period IN (1,2,3)) OR (kind = 4 AND period = 4) OR (kind = 5 AND period = 1))
);

CREATE TABLE rg_limit_changes (
  id            text PRIMARY KEY,
  tenant_id     text NOT NULL,
  user_id       text NOT NULL,
  currency      text NOT NULL,
  kind          smallint NOT NULL,
  period        smallint NOT NULL,
  value         bigint,             -- NULL = 移除限额
  requested_at  timestamptz NOT NULL DEFAULT now(),
  effective_at  timestamptz NOT NULL,
  status        smallint NOT NULL DEFAULT 1 CHECK (status IN (1,2,3)), -- 1待生效 2已生效 3已撤销
  requested_by  text NOT NULL
);
CREATE UNIQUE INDEX rg_limit_changes_one_pending
  ON rg_limit_changes (tenant_id, user_id, currency, kind, period)
  WHERE status = 1;

CREATE TABLE rg_restrictions (
  id          text PRIMARY KEY,
  tenant_id   text NOT NULL,
  user_id     text NOT NULL,
  kind        smallint NOT NULL CHECK (kind IN (1,2)), -- 1冷静期 2自我排除
  starts_at   timestamptz NOT NULL DEFAULT now(),
  ends_at     timestamptz,                            -- NULL = 永久
  source      smallint NOT NULL CHECK (source IN (1,2,3)),
  reason      text NOT NULL DEFAULT '',
  created_by  text NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now(),
  CHECK (ends_at IS NULL OR ends_at > starts_at)
);
CREATE INDEX rg_restrictions_active ON rg_restrictions (tenant_id, user_id, ends_at);

CREATE TABLE rg_usage_sessions (
  tenant_id          text NOT NULL,
  user_id            text NOT NULL,
  client_session_id  text NOT NULL,
  online_seconds     bigint NOT NULL DEFAULT 0 CHECK (online_seconds >= 0),
  last_heartbeat_at  timestamptz NOT NULL DEFAULT now(),
  last_counted_at    timestamptz,
  PRIMARY KEY (tenant_id, user_id, client_session_id)
);

CREATE TABLE rg_usage_daily (
  tenant_id         text NOT NULL,
  user_id           text NOT NULL,
  usage_date        date NOT NULL,
  online_seconds    bigint NOT NULL DEFAULT 0 CHECK (online_seconds >= 0),
  last_heartbeat_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, user_id, usage_date)
);

CREATE TABLE rg_reminders (
  id          text PRIMARY KEY,
  tenant_id   text NOT NULL,
  user_id     text NOT NULL,
  kind        text NOT NULL CHECK (kind IN ('online_time','loss')),
  period_key  text NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now(),
  ack_at      timestamptz,
  UNIQUE (tenant_id, user_id, kind, period_key)
);

CREATE TABLE rg_events (
  id         bigserial PRIMARY KEY,
  tenant_id  text NOT NULL,
  user_id    text NOT NULL,
  action     text NOT NULL,
  detail     jsonb NOT NULL DEFAULT '{}'::jsonb,
  actor      text NOT NULL,
  actor_role text NOT NULL,
  ip         text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now()
);

-- rg_restrictions 与 rg_events 只增不改：拒绝 UPDATE / DELETE / TRUNCATE。
CREATE FUNCTION reject_rg_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'responsible records are append-only' USING ERRCODE = '55000';
END;
$$;

CREATE TRIGGER rg_restrictions_no_update BEFORE UPDATE ON rg_restrictions
FOR EACH ROW EXECUTE FUNCTION reject_rg_append_only();
CREATE TRIGGER rg_restrictions_no_delete BEFORE DELETE ON rg_restrictions
FOR EACH ROW EXECUTE FUNCTION reject_rg_append_only();
CREATE TRIGGER rg_restrictions_no_truncate BEFORE TRUNCATE ON rg_restrictions
FOR EACH STATEMENT EXECUTE FUNCTION reject_rg_append_only();

CREATE TRIGGER rg_events_no_update BEFORE UPDATE ON rg_events
FOR EACH ROW EXECUTE FUNCTION reject_rg_append_only();
CREATE TRIGGER rg_events_no_delete BEFORE DELETE ON rg_events
FOR EACH ROW EXECUTE FUNCTION reject_rg_append_only();
CREATE TRIGGER rg_events_no_truncate BEFORE TRUNCATE ON rg_events
FOR EACH STATEMENT EXECUTE FUNCTION reject_rg_append_only();

COMMIT;
