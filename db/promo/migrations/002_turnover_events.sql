-- 有效投注回报明细：每笔注单恰好投递一次，重复投递在同一事务内去重。
-- 备注：本表只记录投注事件与当时的累加结果，供审计与重放排查；
-- 去重的权威来源是 (tenant_id, bet_id) 主键。
CREATE TABLE promo_turnover_events (
  tenant_id     text NOT NULL,
  bet_id        text NOT NULL,
  user_id       text NOT NULL,
  stake_minor   bigint NOT NULL CHECK (stake_minor >= 0),
  grant_id      text REFERENCES promo_grants(id),
  applied_minor bigint NOT NULL DEFAULT 0 CHECK (applied_minor >= 0),
  created_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, bet_id)
);
CREATE INDEX idx_promo_turnover_events_user ON promo_turnover_events (tenant_id, user_id, created_at);
