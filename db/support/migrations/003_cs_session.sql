BEGIN;

ALTER TABLE support_sessions
  ADD COLUMN IF NOT EXISTS guest_token text,
  ADD COLUMN IF NOT EXISTS deleted_at timestamptz,
  ADD COLUMN IF NOT EXISTS transfer_context jsonb NOT NULL DEFAULT '{}'::jsonb,
  ADD COLUMN IF NOT EXISTS escalated_at timestamptz,
  ADD COLUMN IF NOT EXISTS needs_qa boolean NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS last_assigned_at timestamptz,
  ADD COLUMN IF NOT EXISTS closed_reason text;

ALTER TABLE support_agents
  ADD COLUMN IF NOT EXISTS last_assigned_at timestamptz;

CREATE UNIQUE INDEX IF NOT EXISTS support_sessions_guest_token_uq
  ON support_sessions (tenant_id, guest_token) WHERE guest_token IS NOT NULL;
CREATE INDEX IF NOT EXISTS support_sessions_agent_status_idx
  ON support_sessions (tenant_id, agent_id, status);
CREATE INDEX IF NOT EXISTS support_sessions_retention_idx
  ON support_sessions (tenant_id, user_id, queued_at DESC) WHERE deleted_at IS NULL;

CREATE TABLE IF NOT EXISTS support_session_alerts (
  id             bigserial PRIMARY KEY,
  tenant_id      text NOT NULL,
  session_id     text NOT NULL REFERENCES support_sessions(id),
  message_id     bigint,
  kind           text NOT NULL,
  keyword        text,
  severity       smallint NOT NULL DEFAULT 1,
  detail         text,
  false_positive boolean NOT NULL DEFAULT false,
  created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS support_session_alerts_session_idx
  ON support_session_alerts (tenant_id, session_id, id);

CREATE TABLE IF NOT EXISTS support_session_audit (
  id         bigserial PRIMARY KEY,
  tenant_id  text NOT NULL,
  session_id text,
  actor_type smallint NOT NULL,
  actor_id   text,
  action     text NOT NULL,
  detail     jsonb,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS support_session_audit_session_idx
  ON support_session_audit (tenant_id, session_id, id);

COMMIT;
