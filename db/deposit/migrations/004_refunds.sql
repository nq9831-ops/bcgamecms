BEGIN;

ALTER TABLE deposit_orders
  ADD COLUMN IF NOT EXISTS refunded_minor bigint,
  ADD COLUMN IF NOT EXISTS refunded_at timestamptz;

COMMIT;
