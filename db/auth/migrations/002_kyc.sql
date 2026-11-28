-- 002_kyc.sql — KYC 实名记录（M1 骨架）
-- 单一事实来源：28_数据库设计总纲.md §6.4（kyc_records / kyc_doc_registry）
-- 与 001_init.sql 相同：schema 由连接 search_path 决定，本迁移不硬编码。
-- 安全说明：M1 首轮无密钥体系（04 号文档），doc_no_enc/name_enc 存 SHA-256 占位，
-- 不落明文 PII；生产接入密钥体系后替换为真实字段级加密。

BEGIN;

CREATE TABLE kyc_records (
  id                text PRIMARY KEY,
  tenant_id         text NOT NULL,
  user_id           text NOT NULL REFERENCES users(id),
  level             smallint NOT NULL CHECK (level BETWEEN 1 AND 3),
  doc_type          text NOT NULL,
  doc_no_enc        bytea NOT NULL,                 -- M1 占位：=doc_no_hash，待真实加密
  doc_no_hash       bytea NOT NULL,                 -- SHA-256(证件号)，无 pepper
  cross_tenant_hit  boolean NOT NULL DEFAULT false,
  name_enc          bytea NOT NULL,                 -- M1 占位：SHA-256(姓名)
  dob_enc           bytea,
  front_file_id     text,
  back_file_id      text,
  selfie_file_id    text,
  liveness_score    numeric(5,2),
  face_match_score  numeric(5,2),
  status            smallint NOT NULL,              -- 1待审 2通过 3拒绝 4过期
  reject_code       text,
  reviewer_id       text,
  reviewed_at       timestamptz,
  expires_at        timestamptz,
  created_at        timestamptz NOT NULL DEFAULT now()
);
-- 一证件一账号：租户内唯一，仅对「已通过」生效（ADR-004）
CREATE UNIQUE INDEX uq_kyc_doc ON kyc_records (tenant_id, doc_no_hash) WHERE status = 2;
CREATE INDEX idx_kyc_hash ON kyc_records (doc_no_hash);
CREATE INDEX idx_kyc_user ON kyc_records (user_id, created_at DESC);
CREATE INDEX idx_kyc_pending ON kyc_records (created_at) WHERE status = 1;

-- 跨租户证件登记（全局表，只存 hash 与首个租户，不存租户列表）
CREATE TABLE kyc_doc_registry (
  doc_no_hash     bytea PRIMARY KEY,
  first_tenant_id text NOT NULL,                    -- 跨库引用 tenants，不建 FK
  first_seen_at   timestamptz NOT NULL DEFAULT now(),
  last_seen_at    timestamptz NOT NULL DEFAULT now()
);

COMMIT;
