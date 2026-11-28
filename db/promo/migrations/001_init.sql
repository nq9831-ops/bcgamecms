BEGIN;

CREATE TABLE promo_campaigns (
    id text PRIMARY KEY,
    tenant_id text NOT NULL,
    code text NOT NULL,
    type smallint NOT NULL CHECK (type BETWEEN 1 AND 3),
    status smallint NOT NULL DEFAULT 1 CHECK (status BETWEEN 1 AND 6),
    rules jsonb NOT NULL CHECK (jsonb_typeof(rules) = 'object'),
    rules_version integer NOT NULL DEFAULT 1 CHECK (rules_version > 0),
    start_at timestamptz NOT NULL,
    end_at timestamptz NOT NULL,
    per_user_limit integer NOT NULL DEFAULT 1 CHECK (per_user_limit > 0),
    currency text NOT NULL DEFAULT 'CNY' CHECK (currency <> ''),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, code),
    CHECK (end_at > start_at)
);

CREATE TABLE promo_deposit_events (
    id text PRIMARY KEY,
    tenant_id text NOT NULL,
    deposit_order_id text NOT NULL,
    user_id text NOT NULL,
    currency text NOT NULL,
    amount_minor bigint NOT NULL CHECK (amount_minor > 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, deposit_order_id)
);
CREATE INDEX idx_promo_deposit_user ON promo_deposit_events (tenant_id, user_id, created_at);

CREATE TABLE promo_coupons (
    id text PRIMARY KEY,
    tenant_id text NOT NULL,
    campaign_id text NOT NULL REFERENCES promo_campaigns(id),
    code text NOT NULL UNIQUE,
    user_id text,
    status smallint NOT NULL DEFAULT 1 CHECK (status BETWEEN 1 AND 3),
    issued_at timestamptz NOT NULL DEFAULT now(),
    expire_at timestamptz NOT NULL,
    redeemed_at timestamptz,
    CHECK (redeemed_at IS NULL OR status = 2)
);
CREATE INDEX idx_promo_coupon_user ON promo_coupons (tenant_id, user_id, status);

CREATE TABLE promo_grants (
    id text PRIMARY KEY,
    tenant_id text NOT NULL,
    user_id text NOT NULL,
    campaign_id text NOT NULL REFERENCES promo_campaigns(id),
    coupon_id text UNIQUE REFERENCES promo_coupons(id),
    reward_minor bigint NOT NULL CHECK (reward_minor > 0),
    currency text NOT NULL,
    status smallint NOT NULL DEFAULT 1 CHECK (status BETWEEN 1 AND 3),
    idempotency_key text NOT NULL,
    journal_no text NOT NULL UNIQUE,
    expire_at timestamptz NOT NULL,
    issued_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, idempotency_key),
    CHECK (issued_at IS NULL OR status >= 2)
);
CREATE INDEX idx_promo_grant_user ON promo_grants (tenant_id, user_id, status);
CREATE INDEX idx_promo_grant_campaign_user ON promo_grants (campaign_id, user_id);

CREATE TABLE promo_wagering (
    grant_id text PRIMARY KEY REFERENCES promo_grants(id),
    required_minor bigint NOT NULL CHECK (required_minor >= 0),
    accrued_minor bigint NOT NULL DEFAULT 0 CHECK (accrued_minor >= 0),
    status smallint NOT NULL DEFAULT 1 CHECK (status BETWEEN 1 AND 2),
    release_journal_no text,
    released_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK (accrued_minor <= required_minor),
    CHECK ((status = 1 AND released_at IS NULL) OR (status = 2 AND released_at IS NOT NULL AND release_journal_no IS NOT NULL))
);

COMMIT;
