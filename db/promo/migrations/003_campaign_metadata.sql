BEGIN;

ALTER TABLE promo_campaigns
    ADD COLUMN IF NOT EXISTS name text,
    ADD COLUMN IF NOT EXISTS description text,
    ADD COLUMN IF NOT EXISTS tag text;

UPDATE promo_campaigns
SET name = code
WHERE name IS NULL OR BTRIM(name) = '';

COMMIT;
