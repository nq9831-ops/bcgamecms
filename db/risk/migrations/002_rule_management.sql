BEGIN;

ALTER TABLE risk_rules ADD COLUMN updated_at timestamptz NOT NULL DEFAULT now();

COMMIT;
