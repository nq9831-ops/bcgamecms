BEGIN;

CREATE TABLE vip_tiers (
  tenant_id           text NOT NULL,
  level               smallint NOT NULL CHECK (level >= 0),
  name                text NOT NULL,
  min_turnover_minor  bigint NOT NULL CHECK (min_turnover_minor >= 0),
  rebate_bp           smallint NOT NULL CHECK (rebate_bp BETWEEN 0 AND 10000),
  benefits            jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(benefits) = 'object'),
  created_at          timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, level)
);

CREATE TABLE vip_members (
  tenant_id      text NOT NULL,
  user_id        text NOT NULL,
  level          smallint NOT NULL DEFAULT 0 CHECK (level >= 0),
  turnover_minor bigint NOT NULL DEFAULT 0 CHECK (turnover_minor >= 0),
  currency       text NOT NULL CHECK (currency = upper(currency) AND char_length(currency) BETWEEN 3 AND 8),
  updated_at     timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, user_id),
  CONSTRAINT fk_vip_member_tier FOREIGN KEY (tenant_id, level)
    REFERENCES vip_tiers (tenant_id, level)
);

CREATE TABLE rebate_records (
  tenant_id    text NOT NULL,
  bet_id       text NOT NULL,
  user_id      text NOT NULL,
  currency     text NOT NULL CHECK (currency = upper(currency) AND char_length(currency) BETWEEN 3 AND 8),
  stake_minor  bigint NOT NULL CHECK (stake_minor > 0),
  rate_bp      smallint NOT NULL CHECK (rate_bp BETWEEN 0 AND 10000),
  amount_minor bigint NOT NULL CHECK (amount_minor >= 0),
  status       smallint NOT NULL DEFAULT 1 CHECK (status IN (1, 2)),
  journal_no   text,
  created_at   timestamptz NOT NULL DEFAULT now(),
  updated_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, bet_id),
  UNIQUE (tenant_id, journal_no),
  CONSTRAINT fk_rebate_member FOREIGN KEY (tenant_id, user_id)
    REFERENCES vip_members (tenant_id, user_id)
);

CREATE INDEX idx_rebate_user ON rebate_records (tenant_id, user_id, created_at DESC);

COMMIT;
