-- 008_table_rounds.sql — shared baccarat / dragon-tiger / sic-bo table rounds.
-- Bets remain in the existing bets/bet_items tables so ledger and reporting
-- continue to use one financial source of truth.
BEGIN;

CREATE TABLE table_rounds (
  id             text PRIMARY KEY,
  tenant_id      text NOT NULL,
  table_id       text NOT NULL REFERENCES game_tables(id),
  game_id        text NOT NULL,
  round_no       bigint NOT NULL,
  status         text NOT NULL CHECK (status IN ('scheduled','open','locked','drawing','settled','voided')),
  opened_at      timestamptz NOT NULL DEFAULT now(),
  lock_at        timestamptz NOT NULL,
  draw_at        timestamptz,
  sealed_at      timestamptz,
  settled_at     timestamptz,
  voided_at      timestamptz,
  result         jsonb,
  result_hash    char(64),
  shoe_id        text,
  shoe_position  integer NOT NULL DEFAULT 0,
  created_at     timestamptz NOT NULL DEFAULT now(),
  CHECK (lock_at >= opened_at),
  CHECK (shoe_position >= 0),
  CHECK (
    (status IN ('drawing','settled') AND result IS NOT NULL AND result_hash IS NOT NULL AND sealed_at IS NOT NULL)
    OR
    (status IN ('scheduled','open','locked','voided') AND (result IS NULL OR (result_hash IS NOT NULL AND sealed_at IS NOT NULL)))
  ),
  CHECK (status <> 'settled' OR settled_at IS NOT NULL),
  CHECK (status <> 'voided' OR voided_at IS NOT NULL)
);

CREATE UNIQUE INDEX uq_table_rounds_number
  ON table_rounds (tenant_id, table_id, round_no);

CREATE UNIQUE INDEX uq_table_rounds_active_table
  ON table_rounds (tenant_id, table_id)
  WHERE status IN ('scheduled','open','locked','drawing');

CREATE INDEX idx_table_rounds_results
  ON table_rounds (tenant_id, table_id, round_no DESC)
  WHERE result IS NOT NULL;

CREATE INDEX idx_table_rounds_status
  ON table_rounds (tenant_id, status, lock_at);

CREATE OR REPLACE FUNCTION protect_table_round_result() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF OLD.result IS NULL AND NEW.result IS NOT NULL
     AND NOT (OLD.status = 'locked' AND NEW.status = 'drawing') THEN
    RAISE EXCEPTION 'table round result may only be sealed on locked -> drawing for %', OLD.id
      USING ERRCODE = '23514';
  END IF;
  IF OLD.result IS NOT NULL THEN
    IF NEW.result IS DISTINCT FROM OLD.result
       OR NEW.result_hash IS DISTINCT FROM OLD.result_hash
       OR NEW.sealed_at IS DISTINCT FROM OLD.sealed_at THEN
      RAISE EXCEPTION 'table round result is immutable for %', OLD.id
        USING ERRCODE = '23514';
    END IF;
    IF NEW.status <> OLD.status
       AND NOT ((OLD.status = 'drawing' AND NEW.status = 'settled')
                OR (OLD.status IN ('drawing','settled') AND NEW.status = 'voided')) THEN
      RAISE EXCEPTION 'sealed table round % cannot move from % to %', OLD.id, OLD.status, NEW.status
        USING ERRCODE = '23514';
    END IF;
  END IF;
  RETURN NEW;
END;
$$;

CREATE TRIGGER trg_table_round_result_immutable
BEFORE UPDATE ON table_rounds
FOR EACH ROW EXECUTE FUNCTION protect_table_round_result();

CREATE OR REPLACE FUNCTION protect_table_round_delete() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF OLD.result IS NOT NULL THEN
    RAISE EXCEPTION 'sealed table round result cannot be deleted for %', OLD.id
      USING ERRCODE = '23514';
  END IF;
  RETURN OLD;
END;
$$;

CREATE TRIGGER trg_table_round_sealed_delete
BEFORE DELETE ON table_rounds
FOR EACH ROW EXECUTE FUNCTION protect_table_round_delete();

COMMIT;
