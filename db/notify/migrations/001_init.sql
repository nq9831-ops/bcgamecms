BEGIN;

CREATE TABLE event_outbox (
    id text PRIMARY KEY,
    tenant_id text NOT NULL CHECK (length(btrim(tenant_id)) > 0),
    topic text NOT NULL CHECK (length(btrim(topic)) > 0),
    event_key text NOT NULL CHECK (length(btrim(event_key)) > 0),
    payload jsonb NOT NULL CHECK (jsonb_typeof(payload) = 'object'),
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'done', 'dead')),
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_retry_at timestamptz,
    occurred_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    completed_at timestamptz,
    last_error text,
    UNIQUE (tenant_id, topic, event_key)
);
CREATE INDEX event_outbox_dispatch_idx ON event_outbox (next_retry_at, created_at)
    WHERE status = 'pending';
CREATE INDEX event_outbox_tenant_topic_idx ON event_outbox (tenant_id, topic, created_at DESC);

CREATE TABLE notify_templates (
    id text PRIMARY KEY,
    tenant_id text NOT NULL CHECK (length(btrim(tenant_id)) > 0),
    code text NOT NULL CHECK (length(btrim(code)) > 0),
    locale text NOT NULL CHECK (length(btrim(locale)) > 0),
    channel text NOT NULL CHECK (channel IN ('inapp', 'email', 'sms')),
    subject text NOT NULL DEFAULT '',
    body text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, code, locale, channel)
);
CREATE INDEX notify_templates_lookup_idx ON notify_templates (tenant_id, code, channel, locale);

CREATE TABLE notify_subscriptions (
    id text PRIMARY KEY,
    tenant_id text NOT NULL CHECK (length(btrim(tenant_id)) > 0),
    topic text NOT NULL CHECK (length(btrim(topic)) > 0),
    template_code text NOT NULL CHECK (length(btrim(template_code)) > 0),
    channel text NOT NULL CHECK (channel IN ('inapp', 'email', 'sms')),
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, topic, template_code, channel)
);

CREATE TABLE inapp_messages (
    id text PRIMARY KEY,
    tenant_id text NOT NULL CHECK (length(btrim(tenant_id)) > 0),
    user_id text NOT NULL CHECK (length(btrim(user_id)) > 0),
    event_id text NOT NULL CHECK (length(btrim(event_id)) > 0),
    event_key text NOT NULL CHECK (length(btrim(event_key)) > 0),
    topic text NOT NULL CHECK (length(btrim(topic)) > 0),
    template_code text NOT NULL CHECK (length(btrim(template_code)) > 0),
    subject text NOT NULL DEFAULT '',
    body text NOT NULL,
    locale text NOT NULL,
    read_at timestamptz,
    deleted_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, event_id, template_code, user_id)
);
CREATE INDEX inapp_messages_inbox_idx ON inapp_messages (tenant_id, user_id, created_at DESC)
    WHERE deleted_at IS NULL;
CREATE INDEX inapp_messages_unread_idx ON inapp_messages (tenant_id, user_id)
    WHERE read_at IS NULL AND deleted_at IS NULL;

COMMIT;
