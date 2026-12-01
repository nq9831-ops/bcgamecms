BEGIN;

CREATE TABLE approval_flows (
  flow_code    text NOT NULL,
  version      int NOT NULL,
  steps        jsonb NOT NULL,
  conditions   jsonb NOT NULL DEFAULT '{}',
  sla_minutes  int NOT NULL DEFAULT 1440,
  status       smallint NOT NULL DEFAULT 1,
  created_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (flow_code, version)
);

CREATE TABLE approvals (
  id            text PRIMARY KEY,
  tenant_id     text NOT NULL,
  flow_code     text NOT NULL,
  flow_version  int NOT NULL,
  object_type   text NOT NULL,
  object_id     text NOT NULL,
  status        smallint NOT NULL,
  current_step  smallint NOT NULL DEFAULT 1,
  requested_by  text NOT NULL,
  payload       jsonb NOT NULL DEFAULT '{}',
  created_at    timestamptz NOT NULL DEFAULT now(),
  finished_at   timestamptz
);
CREATE INDEX approvals_pending_idx ON approvals (status, created_at);
CREATE UNIQUE INDEX approvals_open_unique ON approvals (object_type, object_id, flow_code)
  WHERE status = 1;

CREATE TABLE approval_steps (
  id            bigserial PRIMARY KEY,
  approval_id   text NOT NULL REFERENCES approvals(id),
  step_no       smallint NOT NULL,
  mode          text NOT NULL CHECK (mode IN ('any','all')),
  approvers     jsonb NOT NULL,
  status        smallint NOT NULL DEFAULT 1,
  sla_at        timestamptz,
  acted_by      text,
  action        text,
  comment       text,
  acted_at      timestamptz,
  UNIQUE (approval_id, step_no)
);

CREATE TABLE approval_delegations (
  id         text PRIMARY KEY,
  tenant_id  text NOT NULL,
  principal  text NOT NULL,
  delegate   text NOT NULL,
  starts_at  timestamptz NOT NULL,
  ends_at    timestamptz NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, principal, delegate)
);

COMMIT;
