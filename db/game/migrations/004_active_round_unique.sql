BEGIN;

ALTER TABLE rounds ADD COLUMN IF NOT EXISTS ended_at timestamptz;

CREATE UNIQUE INDEX IF NOT EXISTS uq_rounds_active_table
ON rounds (tenant_id, table_id)
WHERE status BETWEEN 1 AND 5;

COMMIT;
