BEGIN;

CREATE TABLE tickets (
    id          text PRIMARY KEY,
    ticket_no   text UNIQUE NOT NULL,
    tenant_id   text NOT NULL,
    user_id     text NOT NULL,
    type        text NOT NULL,
    status      smallint NOT NULL CHECK (status BETWEEN 1 AND 4),
    priority    smallint NOT NULL CHECK (priority BETWEEN 0 AND 3),
    subject     text NOT NULL,
    description text NOT NULL,
    resolved_at timestamptz,
    closed_at   timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE ticket_messages (
    id          bigserial PRIMARY KEY,
    ticket_id   text NOT NULL,
    sender_type smallint NOT NULL CHECK (sender_type BETWEEN 1 AND 4),
    sender_id   text,
    body        text NOT NULL,
    is_internal boolean NOT NULL DEFAULT false,
    created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX idx_tickets_tenant_created
    ON tickets (tenant_id, created_at DESC, id DESC);
CREATE INDEX idx_tickets_tenant_status_created
    ON tickets (tenant_id, status, created_at DESC, id DESC);
CREATE INDEX idx_ticket_messages_ticket_id_id
    ON ticket_messages (ticket_id, id);

COMMIT;
