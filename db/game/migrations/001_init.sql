-- 001_init.sql — M2 游戏内核核心表（最小纵切片：即时局 + 固定赔率 + 单人）
-- 单一事实来源：28_数据库设计总纲.md §7.3~7.4（rounds/bets/bet_items/bet_idempotency）
-- 简化：首轮不分分区（PARTITION BY RANGE 留待容量阶段），分区不影响正确性。
-- 模块独立 schema：由连接 search_path 决定，本迁移不硬编码。

BEGIN;

CREATE TABLE rounds (
  id             text PRIMARY KEY,                  -- {game}:{table}:{round_no}
  tenant_id      text NOT NULL,
  table_id       text NOT NULL,
  kind           smallint NOT NULL DEFAULT 1,       -- 1即时
  round_no       bigint NOT NULL,
  status         smallint NOT NULL,                 -- 1排期 2可下注 3封盘 4开奖中 5结算中 6已结算 7取消 8作废
  opened_at      timestamptz NOT NULL DEFAULT now(),
  lock_at        timestamptz NOT NULL,
  draw_at        timestamptz,
  settled_at     timestamptz,
  result_code    text,
  result_meta    jsonb,
  plugin_version text NOT NULL DEFAULT 'v1',
  created_at     timestamptz NOT NULL DEFAULT now(),
  CHECK (lock_at >= opened_at)
);

CREATE TABLE bets (
  id                text PRIMARY KEY,
  tenant_id         text NOT NULL,
  user_id           text NOT NULL,
  round_id          text NOT NULL,
  round_kind        smallint NOT NULL DEFAULT 1,
  game_id           text NOT NULL,
  table_id          text NOT NULL,
  currency          text NOT NULL,
  total_stake_minor bigint NOT NULL CHECK (total_stake_minor > 0),
  total_payout_minor bigint,
  net_win_minor     bigint,
  odds_snapshot     jsonb NOT NULL,
  status            smallint NOT NULL,              -- 1待确认 2已接受 3拒绝 4已结算 5已取消 6已冲正
  source            smallint NOT NULL DEFAULT 1,
  plugin_version    text NOT NULL DEFAULT 'v1',
  placed_at         timestamptz NOT NULL DEFAULT now(),
  settled_at        timestamptz
);

CREATE TABLE bet_idempotency (
  tenant_id      text NOT NULL,
  idempotency_key text NOT NULL,
  bet_id         text NOT NULL,
  created_at     timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, idempotency_key)
);

CREATE TABLE bet_items (
  bet_id        text NOT NULL,
  item_no       smallint NOT NULL,
  placed_at     timestamptz NOT NULL,
  bet_type      text NOT NULL,
  selection     text NOT NULL,
  stake_minor   bigint NOT NULL CHECK (stake_minor > 0),
  odds_snapshot text NOT NULL,
  status        smallint NOT NULL DEFAULT 1,        -- 1未结算 2赢 3输 4走盘 5取消
  payout_minor  bigint,
  created_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (bet_id, item_no, placed_at)
);

COMMIT;
