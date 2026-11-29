BEGIN;
INSERT INTO permissions(code) VALUES ('payees.view'), ('payees.review')
ON CONFLICT (code) DO NOTHING;
COMMIT;
