-- 002_settlements.sql — 结算意图（Saga 本地凭证，M2）
-- SettleBet 先落意图再记账；补单扫单按意图重放，参数不一致拒绝。
BEGIN;

CREATE TABLE bet_settlements (
  bet_id       text PRIMARY KEY,
  tenant_id    text NOT NULL,
  win          boolean NOT NULL,
  payout_minor bigint NOT NULL CHECK (payout_minor >= 0),
  created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_bet_settlements_tenant ON bet_settlements (tenant_id, created_at);

COMMIT;
