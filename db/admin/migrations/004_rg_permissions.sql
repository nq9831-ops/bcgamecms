BEGIN;
INSERT INTO permissions(code) VALUES ('rg.view'), ('rg.manage')
ON CONFLICT (code) DO NOTHING;
COMMIT;