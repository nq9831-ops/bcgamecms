BEGIN;

ALTER TABLE tickets ADD COLUMN IF NOT EXISTS assignee_id text;
ALTER TABLE tickets ADD COLUMN IF NOT EXISTS skill_group text;
ALTER TABLE tickets ADD COLUMN IF NOT EXISTS related_type text;
ALTER TABLE tickets ADD COLUMN IF NOT EXISTS related_id text;
ALTER TABLE tickets ADD COLUMN IF NOT EXISTS sla_first_response_at timestamptz;
ALTER TABLE tickets ADD COLUMN IF NOT EXISTS sla_resolve_at timestamptz;
ALTER TABLE tickets ADD COLUMN IF NOT EXISTS first_response_at timestamptz;
ALTER TABLE tickets ADD COLUMN IF NOT EXISTS satisfaction smallint;
ALTER TABLE tickets ADD COLUMN IF NOT EXISTS reopened_at timestamptz;
ALTER TABLE tickets DROP CONSTRAINT IF EXISTS tickets_status_check;
ALTER TABLE tickets ADD CONSTRAINT tickets_status_check CHECK (status BETWEEN 1 AND 7);
CREATE INDEX IF NOT EXISTS tickets_assignee_idx ON tickets (assignee_id, status);
CREATE INDEX IF NOT EXISTS tickets_sla_idx ON tickets (status, priority, sla_first_response_at);

CREATE TABLE support_sessions (
  id            text PRIMARY KEY,
  tenant_id     text NOT NULL,
  user_id       text,
  channel       text NOT NULL,
  skill_group   text,
  agent_id      text,
  status        smallint NOT NULL CHECK (status BETWEEN 1 AND 5),
  queued_at     timestamptz NOT NULL DEFAULT now(),
  started_at    timestamptz,
  ended_at      timestamptz,
  rating        smallint,
  rating_tags   text[]
);
CREATE INDEX support_sessions_queue_idx ON support_sessions (tenant_id, status, queued_at);

CREATE TABLE support_messages (
  id            bigserial PRIMARY KEY,
  tenant_id     text NOT NULL,
  session_id    text NOT NULL REFERENCES support_sessions(id),
  sender_type   smallint NOT NULL CHECK (sender_type BETWEEN 1 AND 4),
  sender_id     text,
  content_type  text NOT NULL,
  content       text,
  file_id       text,
  created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX support_messages_seq_idx ON support_messages (session_id, id);

CREATE TABLE support_agents (
  tenant_id     text NOT NULL,
  agent_id      text NOT NULL,
  status        smallint NOT NULL CHECK (status BETWEEN 1 AND 4),
  skill_groups  text[] NOT NULL DEFAULT '{}',
  max_sessions  int NOT NULL DEFAULT 5,
  last_seen_at  timestamptz,
  PRIMARY KEY (tenant_id, agent_id)
);

CREATE TABLE support_quick_replies (
  id         text PRIMARY KEY,
  tenant_id  text NOT NULL,
  title      text NOT NULL,
  body       text NOT NULL,
  variables  text[] NOT NULL DEFAULT '{}',
  sort_order int NOT NULL DEFAULT 0
);

CREATE TABLE ticket_events (
  id          bigserial PRIMARY KEY,
  tenant_id   text NOT NULL,
  ticket_id   text NOT NULL REFERENCES tickets(id),
  event_type  text NOT NULL,
  actor_type  smallint NOT NULL,
  actor_id    text,
  visibility  smallint NOT NULL CHECK (visibility IN (1,2)),
  content     text,
  meta        jsonb,
  created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ticket_events_ticket_idx ON ticket_events (ticket_id, id);

CREATE TABLE faq_articles (
  id           text PRIMARY KEY,
  tenant_id    text NOT NULL,
  category     text NOT NULL,
  slug         text NOT NULL,
  title_i18n   jsonb NOT NULL,
  body_i18n    jsonb NOT NULL,
  keywords     text[],
  status       smallint NOT NULL,
  published_at timestamptz,
  expires_at   timestamptz,
  sort_order   int NOT NULL DEFAULT 0,
  UNIQUE (tenant_id, slug)
);

COMMIT;
