BEGIN;
CREATE TABLE IF NOT EXISTS recon_integrity_findings (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  tenant_id text NOT NULL,
  kind text NOT NULL,
  ref text NOT NULL,
  user_id text,
  currency text,
  details jsonb NOT NULL DEFAULT '{}'::jsonb,
  status smallint NOT NULL DEFAULT 1,
  created_at timestamptz NOT NULL DEFAULT now(),
  closed_at timestamptz,
  operator_id text,
  resolution text
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_recon_integrity_open
  ON recon_integrity_findings (tenant_id, kind, ref) WHERE status = 1;
COMMIT;
