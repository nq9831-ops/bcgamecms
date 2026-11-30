-- 006_rg_indexes.sql — 负责任博彩存款统计索引
-- 单一事实来源：docs/superpowers/specs/2026-12-01-responsible-gambling-design.md §3.2
-- 模块独立 schema：由连接 search_path 决定，本迁移不硬编码 schema。

BEGIN;
CREATE INDEX IF NOT EXISTS idx_deposit_orders_rg
  ON deposit_orders (tenant_id, user_id, currency, created_at);
COMMIT;
