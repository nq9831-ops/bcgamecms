BEGIN;

ALTER TABLE user_2fa DROP CONSTRAINT user_2fa_status_check;
ALTER TABLE user_2fa ADD CONSTRAINT user_2fa_status_check CHECK (status IN (1, 2, 3));

CREATE TABLE kyc_files (
  id         text PRIMARY KEY,
  tenant_id  text NOT NULL,
  user_id    text NOT NULL,
  kind       text NOT NULL,
  path       text NOT NULL,
  mime       text NOT NULL,
  bytes      bigint NOT NULL,
  sha256     text NOT NULL,
  status     smallint NOT NULL DEFAULT 1,
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, user_id, sha256, kind)
);

CREATE INDEX idx_kyc_files_owner_kind ON kyc_files (tenant_id, user_id, kind, created_at DESC);

COMMIT;
