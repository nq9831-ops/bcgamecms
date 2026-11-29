BEGIN;
INSERT INTO permissions(code) VALUES ('games.view'), ('games.manage')
ON CONFLICT (code) DO NOTHING;
COMMIT;
