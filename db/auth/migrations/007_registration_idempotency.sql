BEGIN;

CREATE TABLE IF NOT EXISTS registration_idempotency (
    tenant_id text NOT NULL,
    idempotency_key text NOT NULL,
    request_hash text NOT NULL,
    user_id text,
    status smallint NOT NULL DEFAULT 1 CHECK (status IN (1, 2)),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, idempotency_key),
    CHECK (status IN (1, 2))
);

CREATE INDEX IF NOT EXISTS idx_registration_idempotency_expiry
    ON registration_idempotency (expires_at);

COMMIT;
