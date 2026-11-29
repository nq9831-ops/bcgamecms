-- 004_payee_verifications.sql — Payee verification state machine
-- 单一事实来源：docs/dev-tasks/w25-account-production.md §1
-- 模块独立 schema：schema 由连接 search_path 决定，本迁移不硬编码。

BEGIN;

CREATE TABLE IF NOT EXISTS payee_verifications (
  id            text PRIMARY KEY,
  tenant_id     text NOT NULL,
  payee_id      text NOT NULL REFERENCES payee_accounts(id),
  user_id       text NOT NULL,
  status        smallint NOT NULL CHECK (status IN (1, 2, 3)), -- 1待审 2通过 3拒绝
  submitted_at  timestamptz NOT NULL DEFAULT now(),
  reviewed_at   timestamptz,
  reviewer_id   text,
  reject_code   text
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_payee_verifications_pending
  ON payee_verifications (tenant_id, payee_id) WHERE status = 1;

COMMIT;
