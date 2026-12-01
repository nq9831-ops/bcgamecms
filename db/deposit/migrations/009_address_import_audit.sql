BEGIN;

-- No bootstrap or wildcard grants. Actor names come from DEPOSIT_OPERATORS.
CREATE TABLE deposit_address_import_grants (
  actor     text NOT NULL CHECK (btrim(actor) <> ''),
  tenant_id text NOT NULL CHECK (btrim(tenant_id) <> ''),
  PRIMARY KEY (actor, tenant_id)
);

-- Keep the actor and batch evidence even after the corresponding grant is revoked.
CREATE TABLE deposit_address_import_audits (
  id                 text PRIMARY KEY,
  actor              text NOT NULL,
  tenant_id          text NOT NULL,
  chain              text NOT NULL,
  source_ref         text NOT NULL,
  addresses          text[] NOT NULL,
  imported_addresses text[] NOT NULL,
  imported_count     integer NOT NULL CHECK (imported_count >= 0),
  skipped_count      integer NOT NULL CHECK (skipped_count >= 0),
  created_at         timestamptz NOT NULL DEFAULT now(),
  CHECK (cardinality(addresses) > 0 AND cardinality(addresses) = imported_count + skipped_count),
  CHECK (cardinality(imported_addresses) = imported_count AND imported_addresses <@ addresses)
);
CREATE INDEX idx_deposit_address_import_audits_tenant
  ON deposit_address_import_audits (tenant_id, created_at DESC, id);

COMMIT;
