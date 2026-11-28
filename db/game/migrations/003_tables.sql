-- 003_tables.sql — 桌台、限额与注单后台查询索引
BEGIN;

CREATE TABLE game_tables (
  id             text PRIMARY KEY,
  tenant_id      text NOT NULL,
  game_id        text NOT NULL,
  currency       text NOT NULL,
  min_bet_minor  bigint NOT NULL CHECK (min_bet_minor > 0),
  max_bet_minor  bigint NOT NULL,
  status         smallint NOT NULL DEFAULT 1, -- 1开台 2封盘 3维护 4关台
  odds_config    jsonb NOT NULL DEFAULT '{}'::jsonb,
  created_at     timestamptz NOT NULL DEFAULT now(),
  CHECK (max_bet_minor >= min_bet_minor)
);

ALTER TABLE bet_items ADD COLUMN prize_tier smallint;
ALTER TABLE bet_idempotency ADD COLUMN request_hash text;
ALTER TABLE bet_idempotency ADD COLUMN request_json jsonb;
ALTER TABLE bet_idempotency ADD CONSTRAINT bet_idempotency_request_pair
  CHECK ((request_hash IS NULL) = (request_json IS NULL));

CREATE INDEX idx_game_tables_tenant_game ON game_tables (tenant_id, game_id, status);
CREATE INDEX idx_bet_tenant_round_time ON bets (tenant_id, round_id, placed_at DESC, id DESC);
CREATE INDEX idx_bet_tenant_user_time ON bets (tenant_id, user_id, placed_at DESC, id DESC);
CREATE INDEX idx_bet_tenant_status_time ON bets (tenant_id, status, placed_at DESC, id DESC);
CREATE INDEX idx_bet_tenant_time ON bets (tenant_id, placed_at DESC, id DESC);

COMMIT;
