-- 010_chain_readiness.sql — TRC20 发址就绪门禁
-- 跨进程就绪信号：扫描器（scheduler chainScan）与结算扫单（deposit 服务
-- SweepOpenDeposits）各自成功后写心跳；网关发址要求双心跳新鲜且游标存在。
-- 表建在充值库自身 schema 内（沿用 search_path，不硬编码 schema 名）。

BEGIN;

-- 每 (租户, 服务) 一行，last_success_at 由写入方以成功轮次的时刻覆盖。
CREATE TABLE chain_service_heartbeats (
  tenant_id       text NOT NULL,
  service         text NOT NULL CHECK (service IN ('scan', 'sweep')),
  last_success_at timestamptz NOT NULL,
  detail          text,
  updated_at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, service)
);

-- 起扫检查点的操作审计：与 chain_scan_cursors 覆盖写同事务提交。
-- 授权沿用 009 的 deposit_address_import_grants (actor, tenant_id) 模型。
-- prev_height/prev_hash 记录本次覆盖所替换的旧游标 (height, hash)；首次插入为
-- NULL。前跳（新高度大于旧高度）必须在请求中显式 allow_forward_jump=true，
-- 回退方向无条件放行，两种覆盖都留下旧值证据。
CREATE TABLE chain_checkpoint_audits (
  id          text PRIMARY KEY,
  actor       text NOT NULL,
  tenant_id   text NOT NULL,
  chain       text NOT NULL,
  height      bigint NOT NULL CHECK (height > 0),
  hash        text NOT NULL,
  source_ref  text NOT NULL,
  overwrite   boolean NOT NULL,
  prev_height bigint,
  prev_hash   text,
  created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_chain_checkpoint_audits_tenant
  ON chain_checkpoint_audits (tenant_id, created_at DESC, id);

COMMIT;
