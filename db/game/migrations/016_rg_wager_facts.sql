-- 016_rg_wager_facts.sql — 跨玩法投注事实视图 + 负责任博彩查询索引
-- 单一事实来源：docs/superpowers/specs/2026-12-01-responsible-gambling-design.md §3.2
-- 老虎机（slot_spins.bet_id）、桌台、加拿大28 的注单都落在 bets，不重复计入。
-- 视图只读，不新增写路径。
-- 模块独立 schema：由连接 search_path 决定，本迁移不硬编码 schema。

BEGIN;

CREATE VIEW rg_wager_facts AS
SELECT tenant_id, user_id, currency, id AS bet_id, 'bets'::text AS source,
       total_stake_minor AS stake_minor, COALESCE(total_payout_minor,0) AS payout_minor,
       placed_at, settled_at,
       (status = 4) AS settled, (status IN (2,4)) AS counted
FROM bets
UNION ALL
SELECT tenant_id, user_id, currency, id, 'aviator',
       stake_minor, payout_minor, created_at, settled_at,
       (status = 'settled'), (status IN ('placed','cashed_out','settled'))
FROM aviator_bets
UNION ALL
SELECT tenant_id, user_id, currency, id, 'racing',
       stake_minor, payout_minor, created_at, settled_at,
       (status = 'settled'), (status IN ('placed','settled'))
FROM racing_bets;

CREATE INDEX IF NOT EXISTS idx_bets_rg_placed
  ON bets (tenant_id, user_id, currency, placed_at);
CREATE INDEX IF NOT EXISTS idx_bets_rg_settled
  ON bets (tenant_id, user_id, currency, settled_at);
CREATE INDEX IF NOT EXISTS idx_aviator_bets_rg
  ON aviator_bets (tenant_id, user_id, currency, created_at);
CREATE INDEX IF NOT EXISTS idx_racing_bets_rg
  ON racing_bets (tenant_id, user_id, currency, created_at);

COMMIT;
