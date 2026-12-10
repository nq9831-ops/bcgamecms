BEGIN;

-- export.view grants read access to the W64 export-jobs listing.
-- 007 is already deployed; this migration is additive and repeatable.
INSERT INTO permissions (code) VALUES ('export.view')
ON CONFLICT (code) DO NOTHING;

COMMIT;
