-- 006_kyc_index_hmac.sql — Version KYC blind indexes for independent-key HMAC.
-- Existing rows remain version 1 (legacy SHA-256). New writes use version 2.
-- The legacy registry key is retained so cross-tenant matching can span the
-- migration window without storing a new unkeyed SHA-256 index.

BEGIN;

ALTER TABLE kyc_records
  ADD COLUMN doc_no_hash_version smallint NOT NULL DEFAULT 1
  CHECK (doc_no_hash_version IN (1, 2));

ALTER TABLE kyc_doc_registry
  ADD COLUMN doc_no_hash_version smallint NOT NULL DEFAULT 1
  CHECK (doc_no_hash_version IN (1, 2));

ALTER TABLE kyc_doc_registry DROP CONSTRAINT kyc_doc_registry_pkey;
ALTER TABLE kyc_doc_registry
  ADD CONSTRAINT kyc_doc_registry_pkey PRIMARY KEY (doc_no_hash_version, doc_no_hash);

-- uq_kyc_doc remains the database backstop for one approved document per
-- tenant. Cross-version duplicates are rejected by SubmitKYC against the
-- immutable set of approved version-1 rows; version-1 approvals are blocked
-- until records are migrated or re-collected.
CREATE INDEX idx_kyc_hash_version ON kyc_records (doc_no_hash_version, doc_no_hash);

CREATE TABLE kyc_index_state (
  id               smallint PRIMARY KEY DEFAULT 1 CHECK (id = 1),
  key_fingerprint  bytea NOT NULL CHECK (octet_length(key_fingerprint) = 32),
  created_at       timestamptz NOT NULL DEFAULT now()
);

CREATE OR REPLACE FUNCTION reject_legacy_kyc_approval() RETURNS trigger AS $$
BEGIN
  RAISE EXCEPTION 'legacy kyc index migration required'
    USING ERRCODE = 'check_violation';
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER kyc_reject_legacy_approval
BEFORE UPDATE OF status ON kyc_records
FOR EACH ROW
WHEN (OLD.status = 1 AND NEW.status = 2 AND OLD.doc_no_hash_version = 1)
EXECUTE FUNCTION reject_legacy_kyc_approval();

COMMIT;
