-- 001_init.sql — M1 账户域核心表
-- 单一事实来源：28_数据库设计总纲.md §6.1~6.3（users/user_credentials/sessions）
-- 说明：tenants/currencies 字典表位于账本库（db/ledger/migrations/001_init.sql）。
-- 按 28 §1.5「跨分片引用不建外键」，本迁移的 tenant_id/currency 不建 FK，
-- 一致性由应用层保证；M1 首轮仅用户名注册，phone/email 字段置 NULL 保留。
-- 模块独立 schema（ADR-001）：schema 由部署/测试连接时创建并设 search_path，
-- 本迁移不硬编码 schema，落在连接的 search_path 下。

BEGIN;

CREATE TABLE users (
  id            text PRIMARY KEY,                 -- ULID
  tenant_id     text NOT NULL,
  username      text,
  phone_hash    bytea,
  phone_enc     bytea,
  email_hash    bytea,
  email_enc     bytea,
  status        smallint NOT NULL DEFAULT 1,      -- 1正常 2受限 3冻结 4封禁 5注销
  kyc_level     smallint NOT NULL DEFAULT 0 CHECK (kyc_level BETWEEN 0 AND 3),
  vip_level     smallint NOT NULL DEFAULT 0,
  country       char(2),
  locale        text NOT NULL DEFAULT 'zh-CN',
  currency      text NOT NULL DEFAULT 'CNY',
  timezone      text NOT NULL DEFAULT 'Asia/Shanghai',
  referrer_id   text,
  registered_at timestamptz NOT NULL DEFAULT now(),
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now(),
  deleted_at    timestamptz
);
CREATE UNIQUE INDEX uq_user_username ON users (tenant_id, lower(username)) WHERE username IS NOT NULL;
CREATE UNIQUE INDEX uq_user_phone    ON users (tenant_id, phone_hash)     WHERE phone_hash IS NOT NULL;
CREATE UNIQUE INDEX uq_user_email    ON users (tenant_id, email_hash)     WHERE email_hash IS NOT NULL;
CREATE INDEX idx_user_status ON users (tenant_id, status, created_at DESC);

CREATE TABLE user_credentials (
  user_id             text PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  password_hash       text,                        -- Argon2id
  password_updated_at timestamptz,
  totp_secret_enc     bytea,
  totp_enabled        boolean NOT NULL DEFAULT false,
  recovery_codes_hash text[],
  failed_attempts     smallint NOT NULL DEFAULT 0,
  locked_until        timestamptz,
  updated_at          timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE sessions (
  id            text PRIMARY KEY,                  -- session_id
  user_id       text NOT NULL REFERENCES users(id),
  device_id     text,
  ua_hash       bytea NOT NULL,
  ip_prefix     inet,
  refresh_hash  bytea NOT NULL,                    -- SHA-256(refresh token)
  family_id     text NOT NULL,                     -- 轮换家族
  issued_at     timestamptz NOT NULL DEFAULT now(),
  last_seen_at  timestamptz NOT NULL DEFAULT now(),
  expires_at    timestamptz NOT NULL,
  revoked_at    timestamptz,
  revoke_reason text
);
CREATE UNIQUE INDEX uq_session_refresh ON sessions (refresh_hash);
CREATE INDEX idx_session_user ON sessions (user_id, last_seen_at DESC);
CREATE INDEX idx_session_family ON sessions (family_id);
CREATE INDEX idx_session_expire ON sessions (expires_at) WHERE revoked_at IS NULL;

COMMIT;
