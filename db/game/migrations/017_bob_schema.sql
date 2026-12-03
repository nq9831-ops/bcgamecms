BEGIN;

ALTER TABLE bets ADD COLUMN IF NOT EXISTS rule_version text;
ALTER TABLE bets ADD COLUMN IF NOT EXISTS adjust_seq int NOT NULL DEFAULT 0;
ALTER TABLE bets ADD COLUMN IF NOT EXISTS device_id text;
ALTER TABLE bets ADD COLUMN IF NOT EXISTS client_ip inet;
ALTER TABLE bets ADD COLUMN IF NOT EXISTS last_adjust_id text;

CREATE TABLE bet_exceptions (
  id          text PRIMARY KEY,
  tenant_id   text NOT NULL,
  bet_id      text,
  round_id    text,
  type        text NOT NULL,
  severity    smallint NOT NULL CHECK (severity BETWEEN 1 AND 4),
  payload     jsonb NOT NULL,
  status      smallint NOT NULL CHECK (status BETWEEN 1 AND 3),
  owner_id    text,
  conclusion  text,
  created_at  timestamptz NOT NULL DEFAULT now(),
  closed_at   timestamptz
);
CREATE INDEX idx_exception_queue ON bet_exceptions (tenant_id, status, severity DESC, created_at);
CREATE INDEX idx_exception_bet ON bet_exceptions (bet_id) WHERE bet_id IS NOT NULL;

CREATE TABLE bet_adjustments (
  id             text PRIMARY KEY,
  tenant_id      text NOT NULL,
  bet_id         text NOT NULL,
  adjust_seq     smallint NOT NULL,
  type           text NOT NULL CHECK (type IN ('supplement','cancel','void','recalc')),
  reason_code    text NOT NULL,
  reason_note    text,
  before_amount  bigint,
  after_amount   bigint,
  diff_minor     bigint,
  journal_no     text,
  status         smallint NOT NULL CHECK (status BETWEEN 1 AND 3),
  requested_by   text NOT NULL,
  approved_at    timestamptz,
  related_ticket text,
  created_at     timestamptz NOT NULL DEFAULT now(),
  executed_at    timestamptz,
  UNIQUE (bet_id, adjust_seq)
);
CREATE INDEX bet_adjustments_pending_idx ON bet_adjustments (tenant_id, status, created_at);

CREATE UNIQUE INDEX bet_supplement_unique ON bet_adjustments (bet_id, type)
  WHERE type = 'supplement' AND status = 2;

COMMIT;
