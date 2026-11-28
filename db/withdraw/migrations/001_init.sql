-- 001_init.sql — M1 提现域核心表
-- 单一事实来源：28_数据库设计总纲.md §8.4（withdrawal_orders/payee_accounts/payout_attempts）
-- 模块独立 schema：schema 由连接 search_path 决定，本迁移不硬编码。
-- 说明：payee_accounts 跨域引用（28 号账户域），此处建最小表；tenants 在账本库不建 FK。

BEGIN;

CREATE TABLE payee_accounts (
  id            text PRIMARY KEY,
  tenant_id     text NOT NULL,
  user_id       text NOT NULL,
  name_hash     bytea NOT NULL,
  account_no_hash bytea NOT NULL,
  verified      boolean NOT NULL DEFAULT false,
  created_at    timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, user_id, account_no_hash)
);

CREATE TABLE withdrawal_orders (
  id              text PRIMARY KEY,
  tenant_id       text NOT NULL,
  user_id         text NOT NULL,
  payee_id        text NOT NULL REFERENCES payee_accounts(id),
  amount_minor    bigint NOT NULL CHECK (amount_minor > 0),
  fee_minor       bigint NOT NULL DEFAULT 0 CHECK (fee_minor >= 0),
  net_minor       bigint GENERATED ALWAYS AS (amount_minor - fee_minor) STORED,
  currency        text NOT NULL,
  status          smallint NOT NULL,              -- 1待审 2审核中 3已通过 4打款中 5成功 6失败 7已退回 8拒绝 9取消
  risk_score      int,
  risk_reasons    jsonb,
  idempotency_key text NOT NULL,
  payout_channel  text,
  payout_ref      text,
  reject_code     text,
  reject_note     text,
  created_at      timestamptz NOT NULL DEFAULT now(),
  approved_at     timestamptz,
  paid_at         timestamptz,
  UNIQUE (tenant_id, idempotency_key),
  CHECK (fee_minor < amount_minor)
);
CREATE INDEX idx_withdraw_user ON withdrawal_orders (user_id, created_at DESC);
CREATE INDEX idx_withdraw_queue ON withdrawal_orders (status, created_at) WHERE status IN (1,2,3,4);

CREATE TABLE withdrawal_approvals (
  id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  withdrawal_id text NOT NULL REFERENCES withdrawal_orders(id),
  step          smallint NOT NULL,
  operator_id   text NOT NULL,
  action        text NOT NULL,                    -- approve/reject/request_info
  reason_code   text,
  note          text,
  created_at    timestamptz NOT NULL DEFAULT now(),
  UNIQUE (withdrawal_id, step, operator_id)
);

CREATE TABLE payout_attempts (
  id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  withdrawal_id text NOT NULL REFERENCES withdrawal_orders(id),
  channel       text NOT NULL,
  attempt_no    smallint NOT NULL,
  status        smallint NOT NULL,                -- 1处理中 2成功 3失败
  payout_ref    text,
  error_code    text,
  created_at    timestamptz NOT NULL DEFAULT now(),
  UNIQUE (withdrawal_id, attempt_no)
);

COMMIT;
