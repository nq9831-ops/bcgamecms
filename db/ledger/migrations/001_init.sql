-- 001_init.sql — M0 首轮账本核心表
-- 单一事实来源：28_数据库设计总纲.md §5（账务核心 DDL）
-- 偏离说明：本迁移暂不分分区（PARTITION BY RANGE 留待容量阶段），
-- 仅保留 M0 验证核心不变量所需的表、幂等与触发器；分区不影响正确性。

BEGIN;

CREATE TABLE tenants (
  id            text PRIMARY KEY,
  name          text NOT NULL,
  timezone      text NOT NULL DEFAULT 'UTC',
  base_currency text NOT NULL,
  status        smallint NOT NULL DEFAULT 1,
  created_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE currencies (
  code      text PRIMARY KEY CHECK (code = upper(code) AND char_length(code) BETWEEN 3 AND 8),
  scale     smallint NOT NULL CHECK (scale BETWEEN 0 AND 8),
  symbol    text,
  is_crypto boolean NOT NULL DEFAULT false,
  status    smallint NOT NULL DEFAULT 1
);
INSERT INTO currencies (code, scale, is_crypto) VALUES
  ('CNY', 2, false), ('USD', 2, false), ('USDT', 6, true);

CREATE TABLE chart_of_accounts (
  subject     text PRIMARY KEY,
  type        text NOT NULL CHECK (type IN ('asset','liability','income','expense')),
  normal_side char(1) NOT NULL CHECK (normal_side IN ('D','C')),
  description text NOT NULL
);
INSERT INTO chart_of_accounts (subject, type, normal_side, description) VALUES
  ('USER_WALLET',        'liability', 'C', '用户钱包'),
  ('CHANNEL_IN_TRANSIT', 'asset',     'D', '通道在途资金'),
  ('PLATFORM_REVENUE',   'income',    'C', '平台收入'),
  ('SUSPENSE',           'asset',     'D', '长款/短款挂账');

CREATE TABLE ledger_accounts (
  id          bigint GENERATED ALWAYS AS IDENTITY,
  tenant_id   text NOT NULL REFERENCES tenants(id),
  owner_type  smallint NOT NULL CHECK (owner_type IN (1, 2)),   -- 1用户 2平台
  user_id     text,
  currency    text NOT NULL REFERENCES currencies(code),
  kind        smallint NOT NULL CHECK (kind BETWEEN 1 AND 5),
  subject     text NOT NULL REFERENCES chart_of_accounts(subject),
  normal_side char(1) NOT NULL CHECK (normal_side IN ('D','C')),
  status      smallint NOT NULL DEFAULT 1,
  created_at  timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT ck_owner CHECK (
    (owner_type = 1 AND user_id IS NOT NULL AND kind BETWEEN 1 AND 4 AND subject = 'USER_WALLET')
    OR
    (owner_type = 2 AND user_id IS NULL AND kind = 5 AND subject <> 'USER_WALLET')
  ),
  PRIMARY KEY (id)
);
CREATE UNIQUE INDEX uq_account_user ON ledger_accounts (tenant_id, user_id, currency, kind) WHERE owner_type = 1;
CREATE UNIQUE INDEX uq_account_platform ON ledger_accounts (tenant_id, subject, currency) WHERE owner_type = 2;

CREATE TABLE account_balances (
  account_id         bigint PRIMARY KEY REFERENCES ledger_accounts(id),
  available_minor    bigint NOT NULL DEFAULT 0,
  frozen_minor       bigint NOT NULL DEFAULT 0,
  pending_minor      bigint NOT NULL DEFAULT 0,
  bonus_locked_minor bigint NOT NULL DEFAULT 0,
  version            bigint NOT NULL DEFAULT 0,
  updated_at         timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE ledger_idempotency (
  journal_no text PRIMARY KEY,
  tenant_id  text NOT NULL,
  journal_id bigint,
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE ledger_journals (
  id            bigint GENERATED ALWAYS AS IDENTITY,
  journal_no    text NOT NULL,
  tenant_id     text NOT NULL,
  biz_type      text NOT NULL,
  biz_ref       text NOT NULL,
  currency      text NOT NULL,
  amount_minor  bigint NOT NULL CHECK (amount_minor > 0),
  reversal_of   text,
  group_no      text,
  operator_type smallint NOT NULL,
  operator_id   text,
  memo          text,
  created_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (id)
);
CREATE INDEX idx_journal_biz ON ledger_journals (tenant_id, biz_type, biz_ref);

CREATE TABLE ledger_postings (
  id            bigint GENERATED ALWAYS AS IDENTITY,
  journal_id    bigint NOT NULL REFERENCES ledger_journals(id),
  account_id    bigint NOT NULL REFERENCES ledger_accounts(id),
  bucket        smallint NOT NULL CHECK (bucket BETWEEN 1 AND 4),
  direction     char(1) NOT NULL CHECK (direction IN ('D','C')),
  amount_minor  bigint NOT NULL CHECK (amount_minor > 0),
  balance_after bigint,
  created_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (id)
);
CREATE INDEX idx_posting_account ON ledger_postings (account_id, created_at DESC);
CREATE INDEX idx_posting_journal ON ledger_postings (journal_id);

-- 余额非负（用户账户四桶均 >= 0；平台科目允许为负）
CREATE OR REPLACE FUNCTION assert_balance_nonneg() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE v_owner smallint;
BEGIN
  SELECT owner_type INTO v_owner FROM ledger_accounts WHERE id = NEW.account_id;
  IF v_owner = 1 AND (
       NEW.available_minor < 0 OR NEW.frozen_minor < 0 OR
       NEW.pending_minor < 0 OR NEW.bonus_locked_minor < 0) THEN
    RAISE EXCEPTION 'negative balance on user account %', NEW.account_id
      USING ERRCODE = '23514';
  END IF;
  RETURN NEW;
END $$;

CREATE TRIGGER trg_balance_nonneg
BEFORE INSERT OR UPDATE ON account_balances
FOR EACH ROW EXECUTE FUNCTION assert_balance_nonneg();

-- 单 journal 借贷相等（延迟到提交时校验一次，避免逐分录 SUM）
CREATE OR REPLACE FUNCTION assert_journal_balanced() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE v_diff bigint;
BEGIN
  SELECT COALESCE(SUM(CASE direction WHEN 'D' THEN amount_minor ELSE -amount_minor END), 0)
    INTO v_diff
  FROM ledger_postings
  WHERE journal_id = NEW.id;

  IF v_diff <> 0 THEN
    RAISE EXCEPTION 'journal % unbalanced by %', NEW.journal_no, v_diff
      USING ERRCODE = '23514';
  END IF;
  RETURN NULL;
END $$;

CREATE CONSTRAINT TRIGGER trg_journal_balanced
AFTER INSERT ON ledger_journals
DEFERRABLE INITIALLY DEFERRED
FOR EACH ROW EXECUTE FUNCTION assert_journal_balanced();

COMMIT;
