BEGIN;

ALTER TABLE payment_channels ADD COLUMN IF NOT EXISTS name text;
ALTER TABLE payment_channels ADD COLUMN IF NOT EXISTS eta_minutes integer NOT NULL DEFAULT 0 CHECK (eta_minutes >= 0);

COMMIT;
