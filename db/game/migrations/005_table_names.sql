BEGIN;

ALTER TABLE game_tables ADD COLUMN IF NOT EXISTS name text;
UPDATE game_tables SET name = id WHERE name IS NULL OR name = '';
UPDATE game_tables
SET odds_config = '{"banker":"1.95","player":"2.00","tie":"8.00","bankerPair":"3.50","playerPair":"3.50"}'::jsonb
WHERE odds_config = '{}'::jsonb AND game_id ILIKE '%baccarat%';

COMMIT;
