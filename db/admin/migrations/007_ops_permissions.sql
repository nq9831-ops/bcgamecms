BEGIN;

INSERT INTO permissions (code) VALUES
  ('bob.view'), ('bob.operate'), ('bob.approve'), ('bob.review'), ('bob.audit'),
  ('cms.view'), ('cms.manage'), ('cms.review'),
  ('cs.view'), ('cs.operate'), ('cs.supervise'), ('cs.dispute'),
  ('reports.export'), ('export.approve')
ON CONFLICT (code) DO NOTHING;

COMMIT;
