BEGIN;

CREATE TABLE cs_disputes (
  id                text PRIMARY KEY,
  tenant_id         text NOT NULL,
  ticket_id         text NOT NULL,
  user_id           text NOT NULL,
  category          text NOT NULL CHECK (category IN ('bet','fund','promo')),
  subject           text NOT NULL,
  description       text NOT NULL,
  related_id        text,
  incident_at       timestamptz NOT NULL,
  amount_minor      bigint NOT NULL DEFAULT 0,
  currency          text NOT NULL DEFAULT '',
  status            smallint NOT NULL CHECK (status BETWEEN 1 AND 7),
  decision          text,
  decision_reason   text,
  approval_id       text,
  escalation_reason text,
  created_by        text NOT NULL,
  created_at        timestamptz NOT NULL DEFAULT now(),
  updated_at        timestamptz NOT NULL DEFAULT now(),
  resolved_at       timestamptz
);
CREATE INDEX cs_disputes_tenant_created_idx ON cs_disputes (tenant_id, created_at DESC);
CREATE INDEX cs_disputes_ticket_idx ON cs_disputes (tenant_id, ticket_id);

CREATE TABLE cs_dispute_evidence (
  id           bigserial PRIMARY KEY,
  tenant_id    text NOT NULL,
  dispute_id   text NOT NULL REFERENCES cs_disputes(id),
  kind         text NOT NULL,
  status       text NOT NULL CHECK (status IN ('present','missing')),
  source       text,
  note         text,
  payload      jsonb NOT NULL DEFAULT '{}'::jsonb,
  collected_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, dispute_id, kind)
);
CREATE INDEX cs_dispute_evidence_dispute_idx ON cs_dispute_evidence (tenant_id, dispute_id, kind);

CREATE TABLE cs_dispute_events (
  id         bigserial PRIMARY KEY,
  tenant_id  text NOT NULL,
  dispute_id text NOT NULL REFERENCES cs_disputes(id),
  event_type text NOT NULL,
  actor_id   text,
  note       text,
  meta       jsonb NOT NULL DEFAULT '{}'::jsonb,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX cs_dispute_events_dispute_idx ON cs_dispute_events (tenant_id, dispute_id, id);

CREATE TABLE cs_dispute_appeals (
  id          text PRIMARY KEY,
  tenant_id   text NOT NULL,
  dispute_id  text NOT NULL REFERENCES cs_disputes(id),
  user_id     text NOT NULL,
  reason      text NOT NULL,
  status      smallint NOT NULL CHECK (status BETWEEN 1 AND 3),
  reviewer_id text,
  review_note text,
  created_at  timestamptz NOT NULL DEFAULT now(),
  reviewed_at timestamptz
);
CREATE INDEX cs_dispute_appeals_dispute_idx ON cs_dispute_appeals (tenant_id, dispute_id);

COMMIT;
