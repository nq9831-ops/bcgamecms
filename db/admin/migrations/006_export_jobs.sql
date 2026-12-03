BEGIN;

CREATE TABLE export_jobs (
  id            text PRIMARY KEY,
  tenant_id     text NOT NULL,
  requested_by  text NOT NULL,
  purpose       text NOT NULL,
  object_type   text NOT NULL,
  query         jsonb NOT NULL,
  row_count     int,
  file_id       text,
  status        smallint NOT NULL,
  approved_at   timestamptz,
  expires_at    timestamptz,
  consumed_at   timestamptz,
  created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX export_jobs_tenant_idx ON export_jobs (tenant_id, status, created_at DESC);
CREATE INDEX export_jobs_actor_idx ON export_jobs (tenant_id, requested_by, created_at DESC);

COMMIT;
