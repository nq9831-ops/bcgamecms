BEGIN;

CREATE TABLE draws (
  id                text PRIMARY KEY,
  tenant_id         text NOT NULL,
  game_id           text NOT NULL,
  table_id          text NOT NULL,
  period_no         bigint NOT NULL CHECK (period_no > 0),
  round_no          bigint NOT NULL CHECK (round_no > 0),
  status            text NOT NULL CHECK (status IN (
                      'upcoming', 'betting_open', 'betting_closed', 'draw_pending',
                      'result_published', 'settling', 'settled', 'voided'
                    )),
  commitment        text NOT NULL CHECK (commitment ~ '^[0-9a-f]{64}$'),
  betting_opens_at  timestamptz NOT NULL,
  betting_closes_at timestamptz NOT NULL,
  draw_at           timestamptz NOT NULL,
  revealed_at       timestamptz,
  voided_at         timestamptz,
  void_reason       text,
  created_at        timestamptz NOT NULL DEFAULT now(),
  updated_at        timestamptz NOT NULL DEFAULT now(),
  CHECK (betting_closes_at >= betting_opens_at),
  CHECK (draw_at >= betting_closes_at),
  CHECK ((status = 'voided') = (voided_at IS NOT NULL)),
  CHECK ((status = 'voided') = (void_reason IS NOT NULL)),
  UNIQUE (tenant_id, game_id, table_id, period_no, round_no)
);

CREATE INDEX idx_draws_tenant_created
  ON draws (tenant_id, created_at DESC, id DESC);
CREATE INDEX idx_draws_lifecycle
  ON draws (status, betting_closes_at, id);

-- The outcome is written once in the same transaction as its draw. It is never
-- updated or deleted: an invalid outcome requires void/refund plus a new draw.
CREATE TABLE draw_results (
  draw_id     text PRIMARY KEY REFERENCES draws(id) ON DELETE RESTRICT,
  result      text NOT NULL CHECK (length(result) > 0),
  server_seed text NOT NULL CHECK (server_seed ~ '^[0-9a-f]{64}$'),
  nonce       text NOT NULL CHECK (nonce ~ '^[0-9a-f]{32}$'),
  commitment  text NOT NULL CHECK (commitment ~ '^[0-9a-f]{64}$'),
  created_at  timestamptz NOT NULL DEFAULT now()
);

-- Vault authentication throttling is shared by every application instance.
-- The actor/IP primary key makes the transition to a locked bucket atomic.
-- Result reads are available only inside a transaction that explicitly opts in.
-- FORCE also applies RLS to the table owner; insert-only triggers remain the
-- final backstop once a trusted vault transaction has opted in.
ALTER TABLE draw_results ENABLE ROW LEVEL SECURITY;
ALTER TABLE draw_results FORCE ROW LEVEL SECURITY;
CREATE POLICY draw_results_vault_access ON draw_results
  FOR ALL
  USING (current_setting('draw.vault_access', true) = 'on')
  WITH CHECK (current_setting('draw.vault_access', true) = 'on');

CREATE TABLE draw_vault_rate_limits (
  actor          text NOT NULL,
  ip             text NOT NULL,
  failed_attempts integer NOT NULL CHECK (failed_attempts >= 0),
  locked_until   timestamptz,
  PRIMARY KEY (actor, ip)
);

CREATE TABLE draw_vault_audits (
  id                    bigserial PRIMARY KEY,
  actor                 text NOT NULL,
  tenant_id             text NOT NULL,
  draw_id               text NOT NULL,
  accessed_at           timestamptz NOT NULL DEFAULT now(),
  ip                    text NOT NULL,
  reason                text NOT NULL,
  outcome               text NOT NULL CHECK (outcome IN (
                         'success', 'invalid_password', 'locked', 'not_configured',
                         'invalid_request', 'not_found', 'error'
                       )),
  watermark_expires_at  timestamptz
);

CREATE INDEX idx_draw_vault_audits_draw
  ON draw_vault_audits (tenant_id, draw_id, accessed_at DESC, id DESC);
CREATE INDEX idx_draw_vault_audits_actor
  ON draw_vault_audits (actor, accessed_at DESC, id DESC);

CREATE FUNCTION reject_draw_immutable_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'draw identity, commitment, and schedule are immutable' USING ERRCODE = '55000';
END;
$$;

CREATE TRIGGER draws_identity_commitment_schedule_immutable
BEFORE UPDATE OF
  id, tenant_id, game_id, table_id, period_no, round_no, commitment,
  betting_opens_at, betting_closes_at, draw_at, created_at
ON draws
FOR EACH ROW EXECUTE FUNCTION reject_draw_immutable_mutation();

CREATE FUNCTION reject_draw_result_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'draw_results are insert-only' USING ERRCODE = '55000';
END;
$$;

CREATE TRIGGER draw_results_no_update
BEFORE UPDATE ON draw_results
FOR EACH ROW EXECUTE FUNCTION reject_draw_result_mutation();

CREATE TRIGGER draw_results_no_delete
BEFORE DELETE ON draw_results
FOR EACH ROW EXECUTE FUNCTION reject_draw_result_mutation();

CREATE TRIGGER draw_results_no_truncate
BEFORE TRUNCATE ON draw_results
FOR EACH STATEMENT EXECUTE FUNCTION reject_draw_result_mutation();

CREATE FUNCTION reject_draw_vault_audit_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'draw_vault_audits are append-only' USING ERRCODE = '55000';
END;
$$;

CREATE TRIGGER draw_vault_audits_no_update
BEFORE UPDATE ON draw_vault_audits
FOR EACH ROW EXECUTE FUNCTION reject_draw_vault_audit_mutation();

CREATE TRIGGER draw_vault_audits_no_delete
BEFORE DELETE ON draw_vault_audits
FOR EACH ROW EXECUTE FUNCTION reject_draw_vault_audit_mutation();

CREATE TRIGGER draw_vault_audits_no_truncate
BEFORE TRUNCATE ON draw_vault_audits
FOR EACH STATEMENT EXECUTE FUNCTION reject_draw_vault_audit_mutation();

-- No table privileges are granted implicitly. The migration owner and the
-- dedicated application role must be granted only SELECT/INSERT as appropriate;
-- UPDATE/DELETE remain denied and the triggers above are the final backstop.
REVOKE ALL ON draw_results FROM PUBLIC;
REVOKE ALL ON draw_vault_rate_limits FROM PUBLIC;
REVOKE UPDATE, DELETE, TRUNCATE ON draw_vault_audits FROM PUBLIC;

COMMIT;
