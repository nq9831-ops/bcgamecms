BEGIN;

-- Immutable, append-only Canada28 payout tables. A bet pins both the version
-- and the evaluated multiplier in its odds snapshot.
CREATE TABLE canada28_odds (
  tenant_id     text NOT NULL,
  version       bigint NOT NULL CHECK (version > 0),
  config_json   jsonb NOT NULL,
  config_hash   text NOT NULL CHECK (config_hash ~ '^[0-9a-f]{64}$'),
  created_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, version)
);

CREATE INDEX idx_bets_canada28_round ON bets (tenant_id, round_id, status)
  WHERE game_id = 'canada28';

CREATE FUNCTION reject_canada28_odds_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'canada28 odds versions are immutable' USING ERRCODE = '55000';
END;
$$;

CREATE TRIGGER canada28_odds_no_update
BEFORE UPDATE ON canada28_odds
FOR EACH ROW EXECUTE FUNCTION reject_canada28_odds_mutation();

CREATE TRIGGER canada28_odds_no_delete
BEFORE DELETE ON canada28_odds
FOR EACH ROW EXECUTE FUNCTION reject_canada28_odds_mutation();

CREATE TRIGGER canada28_odds_no_truncate
BEFORE TRUNCATE ON canada28_odds
FOR EACH STATEMENT EXECUTE FUNCTION reject_canada28_odds_mutation();

REVOKE ALL ON canada28_odds FROM PUBLIC;

-- Administrative mutations are audited in the same transaction as the state
-- change. The actor is supplied by the authenticated handler, never the client.
CREATE TABLE canada28_admin_audits (
  id          bigserial PRIMARY KEY,
  actor       text NOT NULL CHECK (length(btrim(actor)) > 0),
  tenant_id   text NOT NULL,
  action      text NOT NULL CHECK (action IN (
                'odds.update', 'period.create', 'period.close',
                'period.reveal', 'period.settle', 'period.void'
              )),
  ref         text NOT NULL,
  before_json jsonb,
  after_json  jsonb NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX idx_canada28_admin_audits_tenant_created
  ON canada28_admin_audits (tenant_id, created_at DESC, id DESC);
CREATE INDEX idx_canada28_admin_audits_ref
  ON canada28_admin_audits (tenant_id, ref, id DESC);

CREATE FUNCTION reject_canada28_admin_audit_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'canada28 admin audits are append-only' USING ERRCODE = '55000';
END;
$$;

CREATE TRIGGER canada28_admin_audits_no_update
BEFORE UPDATE ON canada28_admin_audits
FOR EACH ROW EXECUTE FUNCTION reject_canada28_admin_audit_mutation();

CREATE TRIGGER canada28_admin_audits_no_delete
BEFORE DELETE ON canada28_admin_audits
FOR EACH ROW EXECUTE FUNCTION reject_canada28_admin_audit_mutation();

CREATE TRIGGER canada28_admin_audits_no_truncate
BEFORE TRUNCATE ON canada28_admin_audits
FOR EACH STATEMENT EXECUTE FUNCTION reject_canada28_admin_audit_mutation();

REVOKE ALL ON canada28_admin_audits FROM PUBLIC;

COMMIT;
