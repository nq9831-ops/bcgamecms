-- Apply this migration with the admin RBAC schema selected in search_path.
-- It extends W26's permission dictionary without changing principals or roles.
BEGIN;
INSERT INTO permissions(code) VALUES
  ('recon.import'), ('recon.view'), ('recon.run')
ON CONFLICT (code) DO NOTHING;
COMMIT;
