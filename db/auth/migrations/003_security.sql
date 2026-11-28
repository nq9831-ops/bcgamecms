-- 003_security.sql — 账户安全域：TOTP 2FA、可轮换会话令牌、PII 密文列、KYC 审核留痕
-- 单一事实来源：10_账户与身份域.md §3.3/§5、04_通信加密与密钥体系.md §4/§5、
--               29_业务规则与领域模型总纲.md §1.3
-- 与 001/002 相同：schema 由连接 search_path 决定，本迁移不硬编码；
-- 跨 schema 不建外键（ADR-001/002）。
-- 密文列格式 vN:<base64url nonce>:<base64url ct||tag>（internal/cryptox），
-- 明文 PII 不入库、不进日志；旧 hash 列保留用于等值查询与历史兼容。

BEGIN;

-- TOTP 两步验证（10 号 AUTH-022）。状态：1待激活 2已启用。
CREATE TABLE user_2fa (
  user_id        text PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  secret_enc     text NOT NULL,                   -- cryptox 密文，绝不落明文种子
  status         smallint NOT NULL DEFAULT 1 CHECK (status IN (1, 2)),
  activated_at   timestamptz,
  last_used_step bigint,                          -- 已消费的 TOTP 时间步，重放拒绝
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now()
);

-- 可轮换会话令牌（04 §4.2）：只存 SHA-256；family_id 贯穿一条轮换链，
-- 旧 refresh 被重放时整族吊销。
CREATE TABLE session_tokens (
  id            text PRIMARY KEY,                 -- ULID
  token_hash    bytea NOT NULL,                   -- SHA-256(token)
  user_id       text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  family_id     text NOT NULL,
  kind          smallint NOT NULL CHECK (kind IN (1, 2)),  -- 1 access 2 refresh
  issued_at     timestamptz NOT NULL DEFAULT now(),
  expires_at    timestamptz NOT NULL,
  revoked_at    timestamptz,
  revoke_reason text,                             -- ROTATED/REVOKED/REUSE_DETECTED
  rotated_from  text                              -- 上一代 refresh 的 token id
);
CREATE UNIQUE INDEX uq_session_token_hash ON session_tokens (token_hash);
CREATE INDEX idx_session_token_user ON session_tokens (user_id, issued_at DESC);
CREATE INDEX idx_session_token_family ON session_tokens (family_id);
CREATE INDEX idx_session_token_expire ON session_tokens (expires_at) WHERE revoked_at IS NULL;

-- PII 字段级密文（04 §5.2）。等值查询继续走 phone_hash/email_hash/doc_no_hash。
ALTER TABLE users ADD COLUMN phone_cipher text;
ALTER TABLE users ADD COLUMN email_cipher text;
ALTER TABLE kyc_records ADD COLUMN doc_no_cipher text;
ALTER TABLE kyc_records ADD COLUMN name_cipher text;

-- KYC 审核留痕：每次通过/拒绝追加一行，不 UPDATE/DELETE（10 号 §5.3 审计）。
CREATE TABLE kyc_review_logs (
  id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  record_id   text NOT NULL REFERENCES kyc_records(id),
  reviewer_id text NOT NULL,
  action      text NOT NULL CHECK (action IN ('APPROVE', 'REJECT')),
  reject_code text,
  created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_kyc_review_log_record ON kyc_review_logs (record_id, created_at DESC);

COMMIT;
