-- 001_init.sql — M1 充值域核心表
-- 单一事实来源：28_数据库设计总纲.md §8.1~8.3（payment_channels/deposit_orders/payment_callbacks/payment_nonces）
-- 说明：tenants 字典表位于账本库（db/ledger/migrations/001_init.sql）。
-- 按 28 §1.5「跨分片引用不建外键」，本迁移的 tenant_id/currency 不建 FK，
-- 一致性由应用层保证。
-- 模块独立 schema（ADR-001）：schema 由部署/测试连接时创建并设 search_path，
-- 本迁移不硬编码 schema，落在连接的 search_path 下。

BEGIN;

CREATE TABLE payment_channels (
  id            text PRIMARY KEY,                 -- bank_cn_01
  tenant_id     text NOT NULL,
  code          text NOT NULL,
  type          text NOT NULL,                    -- bank/ewallet/qr/crypto/runner
  currency      text NOT NULL,
  status        smallint NOT NULL DEFAULT 1,      -- 1启用 2停用 3维护
  fee_bp        int NOT NULL DEFAULT 0 CHECK (fee_bp BETWEEN 0 AND 10000),
  min_minor     bigint NOT NULL CHECK (min_minor > 0),
  max_minor     bigint NOT NULL,
  UNIQUE (tenant_id, code),
  CHECK (max_minor >= min_minor)
);

CREATE TABLE deposit_orders (
  id              text PRIMARY KEY,               -- ULID
  tenant_id       text NOT NULL,
  user_id         text NOT NULL,
  channel_id      text NOT NULL REFERENCES payment_channels(id),
  amount_minor    bigint NOT NULL CHECK (amount_minor > 0),
  fee_minor       bigint NOT NULL DEFAULT 0 CHECK (fee_minor >= 0),
  credited_minor  bigint,
  currency        text NOT NULL,
  status          smallint NOT NULL,              -- 1待支付 2支付中 3已支付 4已入账 5失败 6关闭 7挂账
  channel_order_id text,
  pay_url         text,
  idempotency_key text NOT NULL,
  is_first_deposit boolean NOT NULL DEFAULT false,
  expires_at      timestamptz NOT NULL,
  paid_at         timestamptz,
  credited_at     timestamptz,
  created_at      timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, idempotency_key)
);
CREATE INDEX idx_deposit_user ON deposit_orders (user_id, created_at DESC);
CREATE INDEX idx_deposit_open ON deposit_orders (status, expires_at) WHERE status IN (1, 2);

CREATE TABLE payment_callbacks (
  id               bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  tenant_id        text NOT NULL,
  channel_id       text NOT NULL,
  channel_order_id text,
  order_id         text,
  event_type       text NOT NULL,                 -- paid/failed/refunded
  raw_body         bytea,
  verify_status    smallint NOT NULL,             -- 1通过 2失败
  process_status   smallint NOT NULL,             -- 1已处理 2挂账 3重复 4拒绝
  nonce            text,
  received_at      timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX uq_callback_event
  ON payment_callbacks (channel_id, channel_order_id, event_type)
  WHERE channel_order_id IS NOT NULL;

-- 重放防护
CREATE TABLE payment_nonces (
  channel_id text NOT NULL,
  nonce      text NOT NULL,
  used_at    timestamptz,
  PRIMARY KEY (channel_id, nonce)
);

COMMIT;
