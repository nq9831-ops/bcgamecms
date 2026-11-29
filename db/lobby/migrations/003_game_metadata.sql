BEGIN;

ALTER TABLE lobby_games ADD COLUMN IF NOT EXISTS created_at timestamptz;
UPDATE lobby_games SET created_at = now() WHERE created_at IS NULL;
ALTER TABLE lobby_games ALTER COLUMN created_at SET DEFAULT now();
ALTER TABLE lobby_games ALTER COLUMN created_at SET NOT NULL;

CREATE INDEX IF NOT EXISTS idx_lobby_games_recent
    ON lobby_games (tenant_id, status, created_at DESC, id DESC);

COMMIT;
