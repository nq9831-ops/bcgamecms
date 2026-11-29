-- 008_normalize_sicbo_game_id.sql — align the catalog with the native plugin ID.
-- Older W42 databases seeded dice-sicbo. Keep the asset key/paths unchanged,
-- but normalize operational identifiers so dice.sicbo can pass catalog checks.

BEGIN;

UPDATE game_catalog
SET game_id = 'dice.sicbo', updated_at = now()
WHERE game_id = 'dice-sicbo';

DO $$
BEGIN
  IF to_regclass('game_tables') IS NOT NULL THEN
    UPDATE game_tables
    SET game_id = 'dice.sicbo'
    WHERE game_id = 'dice-sicbo';
  END IF;
END;
$$;

COMMIT;
