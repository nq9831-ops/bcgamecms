BEGIN;

CREATE TABLE agents (
  tenant_id        text NOT NULL,
  user_id          text NOT NULL,
  parent_id        text,
  code             text NOT NULL CHECK (char_length(code) BETWEEN 6 AND 10),
  status           smallint NOT NULL DEFAULT 1 CHECK (status IN (1, 2, 3)),
  commission_basis smallint NOT NULL DEFAULT 2 CHECK (commission_basis IN (1, 2)),
  created_at       timestamptz NOT NULL DEFAULT now(),
  updated_at       timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, user_id),
  UNIQUE (tenant_id, code),
  CONSTRAINT fk_agent_parent FOREIGN KEY (tenant_id, parent_id)
    REFERENCES agents (tenant_id, user_id),
  CONSTRAINT ck_agent_no_self_parent CHECK (parent_id IS DISTINCT FROM user_id)
);

CREATE INDEX idx_agents_parent ON agents (tenant_id, parent_id);

CREATE TABLE commission_plans (
  id             text PRIMARY KEY,
  tenant_id      text NOT NULL,
  level          smallint NOT NULL CHECK (level BETWEEN 1 AND 5),
  basis          smallint NOT NULL CHECK (basis IN (1, 2)),
  rate_bp        smallint NOT NULL CHECK (rate_bp BETWEEN 0 AND 10000),
  effective_from timestamptz NOT NULL,
  effective_to   timestamptz,
  created_at     timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, level, basis, effective_from),
  CONSTRAINT ck_commission_plan_period CHECK (effective_to IS NULL OR effective_to > effective_from)
);

CREATE TABLE commission_records (
  id              text PRIMARY KEY,
  tenant_id       text NOT NULL,
  agent_id        text NOT NULL,
  period          text NOT NULL,
  currency        text NOT NULL CHECK (currency = upper(currency) AND char_length(currency) BETWEEN 3 AND 8),
  basis           smallint NOT NULL CHECK (basis IN (1, 2)),
  base_minor      bigint NOT NULL,
  carry_in_minor  bigint NOT NULL DEFAULT 0 CHECK (carry_in_minor <= 0),
  carry_out_minor bigint NOT NULL DEFAULT 0 CHECK (carry_out_minor <= 0),
  rate_bp         smallint NOT NULL CHECK (rate_bp BETWEEN 0 AND 10000),
  amount_minor    bigint NOT NULL CHECK (amount_minor >= 0),
  status          smallint NOT NULL DEFAULT 1 CHECK (status IN (1, 2, 3)),
  journal_no      text,
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, agent_id, period, currency),
  UNIQUE (tenant_id, journal_no),
  CONSTRAINT fk_commission_agent FOREIGN KEY (tenant_id, agent_id)
    REFERENCES agents (tenant_id, user_id)
);

CREATE INDEX idx_commission_agent_period ON commission_records (tenant_id, agent_id, period);

COMMIT;
