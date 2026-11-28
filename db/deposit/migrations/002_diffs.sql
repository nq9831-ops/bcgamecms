-- 002_diffs.sql — 充值差异池（对齐 14 号 REC-020/021/024；只追加）
-- diff_minor = COALESCE(platform_minor,0) - COALESCE(channel_minor,0)
-- 正=短款（平台应收 > 通道实收），负=长款（通道多出）。
BEGIN;

CREATE TABLE deposit_diffs (
  id                bigserial PRIMARY KEY,
  tenant_id         text NOT NULL,
  type              smallint NOT NULL,      -- 1金额不符 2长款(平台无单) 3状态不符
  order_id          text,
  user_id           text,
  channel_id        text,
  channel_order_id  text,
  platform_minor    bigint,
  channel_minor     bigint,
  diff_minor        bigint NOT NULL DEFAULT 0,
  currency          text,
  status            smallint NOT NULL DEFAULT 1, -- 1待处理 2待复核 3已关闭
  reason_code       text,
  resolution        text,
  submitted_by      text,
  approved_by       text,
  created_at        timestamptz NOT NULL DEFAULT now(),
  resolved_at       timestamptz
);
CREATE UNIQUE INDEX uq_deposit_diff_order
  ON deposit_diffs (tenant_id, order_id, type) WHERE order_id IS NOT NULL;
CREATE UNIQUE INDEX uq_deposit_diff_channel
  ON deposit_diffs (tenant_id, channel_id, channel_order_id, type)
  WHERE order_id IS NULL AND channel_order_id IS NOT NULL;
CREATE INDEX idx_deposit_diff_status ON deposit_diffs (status, created_at);

COMMIT;
