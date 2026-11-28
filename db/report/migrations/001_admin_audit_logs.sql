BEGIN;

CREATE TABLE admin_audit_logs (
  id             bigserial PRIMARY KEY,
  actor          text NOT NULL,
  method         text NOT NULL,
  path           text NOT NULL,
  params_summary jsonb NOT NULL DEFAULT '{}'::jsonb,
  status_code    integer NOT NULL,
  ip             text,
  user_agent     text,
  created_at     timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX idx_admin_audit_created_at
  ON admin_audit_logs (created_at DESC);
CREATE INDEX idx_admin_audit_actor_created_at
  ON admin_audit_logs (actor, created_at DESC);
CREATE INDEX idx_admin_audit_method_path_created_at
  ON admin_audit_logs (method, path, created_at DESC);
CREATE INDEX idx_admin_audit_status_created_at
  ON admin_audit_logs (status_code, created_at DESC);

COMMIT;
