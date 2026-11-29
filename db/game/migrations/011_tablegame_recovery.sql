-- 011_tablegame_recovery.sql — durable bet-claim and card-shoe state.
-- A claim is kept after a failed placement so a refunded freeze can never be
-- retried as a free bet. Card shoes live in PostgreSQL rather than process memory
-- so restarting or scaling tablegame instances cannot reshuffle an active shoe.
BEGIN;

ALTER TABLE bet_idempotency
  ADD COLUMN status text NOT NULL DEFAULT 'pending';

ALTER TABLE bet_idempotency
  ADD CONSTRAINT bet_idempotency_status_check
  CHECK (status IN ('pending','placed','refunding','refunded'));

UPDATE bet_idempotency bi
SET status = 'placed'
WHERE EXISTS (
  SELECT 1 FROM bets b WHERE b.id = bi.bet_id AND b.tenant_id = bi.tenant_id
);

CREATE INDEX idx_bet_idempotency_recovery
  ON bet_idempotency (tenant_id, status)
  WHERE status IN ('pending','refunding');

CREATE TABLE table_shoes (
  id          text PRIMARY KEY,
  tenant_id   text NOT NULL,
  table_id    text NOT NULL REFERENCES game_tables(id),
  decks       integer NOT NULL CHECK (decks BETWEEN 1 AND 8),
  cards       jsonb NOT NULL CHECK (jsonb_typeof(cards) = 'array'),
  position    integer NOT NULL DEFAULT 0,
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT table_shoes_position_check
    CHECK (position >= 0 AND position <= jsonb_array_length(cards)),
  CONSTRAINT table_shoe_per_table UNIQUE (tenant_id, table_id)
);

COMMIT;
