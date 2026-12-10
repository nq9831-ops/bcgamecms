BEGIN;

CREATE TABLE IF NOT EXISTS ticket_sla_state (
    tenant_id          text NOT NULL,
    ticket_id          text NOT NULL REFERENCES tickets(id),
    escalation_level   smallint NOT NULL DEFAULT 0 CHECK (escalation_level BETWEEN 0 AND 3),
    first_breached_at  timestamptz,
    resolve_breached_at timestamptz,
    alerted_at         timestamptz,
    updated_at         timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, ticket_id)
);
CREATE INDEX IF NOT EXISTS ticket_sla_breach_idx
    ON ticket_sla_state (tenant_id, escalation_level, alerted_at);

CREATE TABLE IF NOT EXISTS ticket_followups (
    id          text PRIMARY KEY,
    tenant_id   text NOT NULL,
    ticket_id   text NOT NULL REFERENCES tickets(id),
    user_id     text NOT NULL,
    score       smallint NOT NULL CHECK (score BETWEEN 1 AND 5),
    comment     text,
    status      smallint NOT NULL DEFAULT 1 CHECK (status BETWEEN 1 AND 3),
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ticket_followups_tenant_idx
    ON ticket_followups (tenant_id, status, created_at DESC);

CREATE TABLE IF NOT EXISTS support_access_logs (
    id           bigserial PRIMARY KEY,
    tenant_id    text NOT NULL,
    actor_type   smallint NOT NULL DEFAULT 2,
    actor_id     text NOT NULL,
    action       text NOT NULL,
    object_type  text NOT NULL,
    object_id    text NOT NULL,
    detail       jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS support_access_logs_tenant_actor_idx
    ON support_access_logs (tenant_id, actor_id, created_at DESC);

CREATE TABLE IF NOT EXISTS faq_synonyms (
    tenant_id   text NOT NULL,
    term        text NOT NULL,
    synonyms    text[] NOT NULL DEFAULT '{}',
    PRIMARY KEY (tenant_id, term)
);

CREATE INDEX IF NOT EXISTS faq_articles_active_idx
    ON faq_articles (tenant_id, status, published_at, expires_at, sort_order);

COMMIT;
