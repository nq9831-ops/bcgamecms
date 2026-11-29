-- 009_slots.sql — shared fruit-machine/mahjong slot rules and sealed spins.
-- Rule versions are append-only. A spin pins the rule version in bets.odds_snapshot
-- at acceptance; its result may transition pending -> sealed -> settled, but the
-- sealed grid, paylines, payout and hash can never be changed or deleted.
BEGIN;

CREATE TABLE slot_configs (
  id                text PRIMARY KEY,
  tenant_id         text NOT NULL,
  game_id           text NOT NULL CHECK (game_id IN ('fruit-machine', 'mahjong')),
  version           bigint NOT NULL CHECK (version > 0),
  target_rtp_bps    smallint NOT NULL CHECK (target_rtp_bps BETWEEN 9000 AND 9800),
  target_hit_bps    smallint NOT NULL CHECK (target_hit_bps BETWEEN 100 AND 8000),
  volatility        text NOT NULL CHECK (volatility IN ('low', 'medium', 'high')),
  enabled           boolean NOT NULL,
  displayed         boolean NOT NULL,
  prize_pool_minor  bigint NOT NULL CHECK (prize_pool_minor > 0),
  stake_unit_minor  bigint NOT NULL CHECK (stake_unit_minor > 0 AND stake_unit_minor % 10000 = 0),
  config_json       jsonb NOT NULL,
  config_hash       text NOT NULL CHECK (char_length(config_hash) = 64),
  created_at        timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, game_id, version)
);

CREATE TABLE slot_spins (
  id             text PRIMARY KEY,
  tenant_id      text NOT NULL,
  user_id        text NOT NULL,
  bet_id         text NOT NULL UNIQUE REFERENCES bets(id),
  game_id        text NOT NULL CHECK (game_id IN ('fruit-machine', 'mahjong')),
  config_id      text NOT NULL REFERENCES slot_configs(id),
  rule_version   bigint NOT NULL,
  currency       text NOT NULL,
  stake_minor    bigint NOT NULL CHECK (stake_minor > 0),
  status         smallint NOT NULL DEFAULT 1 CHECK (status IN (1, 2, 3)), -- 1 pending 2 sealed 3 settled
  grid           jsonb,
  lines          jsonb,
  payout_minor   bigint CHECK (payout_minor >= 0),
  result_hash    text CHECK (result_hash IS NULL OR char_length(result_hash) = 64),
  created_at     timestamptz NOT NULL DEFAULT now(),
  sealed_at      timestamptz,
  settled_at     timestamptz,
  FOREIGN KEY (tenant_id, game_id, rule_version)
    REFERENCES slot_configs (tenant_id, game_id, version),
  CHECK (
    (status = 1 AND result_hash IS NULL AND grid IS NULL AND lines IS NULL AND payout_minor IS NULL AND sealed_at IS NULL AND settled_at IS NULL)
    OR
    (status = 2 AND result_hash IS NOT NULL AND grid IS NOT NULL AND lines IS NOT NULL AND payout_minor IS NOT NULL AND sealed_at IS NOT NULL AND settled_at IS NULL)
    OR
    (status = 3 AND result_hash IS NOT NULL AND grid IS NOT NULL AND lines IS NOT NULL AND payout_minor IS NOT NULL AND sealed_at IS NOT NULL AND settled_at IS NOT NULL)
  )
);

CREATE INDEX idx_slot_configs_active ON slot_configs (tenant_id, game_id, version DESC);
CREATE INDEX idx_slot_spins_tenant_game_time ON slot_spins (tenant_id, game_id, created_at DESC, id DESC);
CREATE INDEX idx_slot_spins_user_time ON slot_spins (tenant_id, user_id, created_at DESC, id DESC);
CREATE INDEX idx_slot_spins_pending ON slot_spins (created_at, id) WHERE status = 1;

CREATE FUNCTION slot_configs_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'slot_configs are append-only' USING ERRCODE = '23514';
END;
$$;

CREATE TRIGGER trg_slot_configs_append_only
BEFORE UPDATE OR DELETE ON slot_configs
FOR EACH ROW EXECUTE FUNCTION slot_configs_append_only();

CREATE FUNCTION slot_spins_sealed_immutable() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'DELETE' THEN
    RAISE EXCEPTION 'slot_spins cannot be deleted' USING ERRCODE = '23514';
  END IF;
  IF NEW.id IS DISTINCT FROM OLD.id
     OR NEW.tenant_id IS DISTINCT FROM OLD.tenant_id
     OR NEW.user_id IS DISTINCT FROM OLD.user_id
     OR NEW.bet_id IS DISTINCT FROM OLD.bet_id
     OR NEW.game_id IS DISTINCT FROM OLD.game_id
     OR NEW.config_id IS DISTINCT FROM OLD.config_id
     OR NEW.rule_version IS DISTINCT FROM OLD.rule_version
     OR NEW.currency IS DISTINCT FROM OLD.currency
     OR NEW.stake_minor IS DISTINCT FROM OLD.stake_minor
     OR NEW.created_at IS DISTINCT FROM OLD.created_at THEN
    RAISE EXCEPTION 'slot_spins identity and stake are immutable' USING ERRCODE = '23514';
  END IF;
  IF OLD.result_hash IS NOT NULL AND (
       NEW.grid IS DISTINCT FROM OLD.grid
       OR NEW.lines IS DISTINCT FROM OLD.lines
       OR NEW.payout_minor IS DISTINCT FROM OLD.payout_minor
       OR NEW.result_hash IS DISTINCT FROM OLD.result_hash
       OR NEW.sealed_at IS DISTINCT FROM OLD.sealed_at) THEN
    RAISE EXCEPTION 'sealed slot result is immutable' USING ERRCODE = '23514';
  END IF;
  IF NOT ((OLD.status = 1 AND NEW.status = 2 AND OLD.result_hash IS NULL)
          OR (OLD.status = 2 AND NEW.status = 3)
          OR (OLD.status = NEW.status AND NEW.status = 2)) THEN
    RAISE EXCEPTION 'invalid slot spin status transition % -> %', OLD.status, NEW.status
      USING ERRCODE = '23514';
  END IF;
  RETURN NEW;
END;
$$;

CREATE TRIGGER trg_slot_spins_sealed_immutable
BEFORE UPDATE OR DELETE ON slot_spins
FOR EACH ROW EXECUTE FUNCTION slot_spins_sealed_immutable();

COMMIT;
