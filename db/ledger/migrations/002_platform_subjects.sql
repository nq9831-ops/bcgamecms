-- 补齐平台科目：W05 打款结算（BANK_SETTLEMENT）与 W07 赠金成本（PLATFORM_PROMO_EXPENSE）。
-- 缺少科目会导致 ledger.EnsurePlatformAccount 在创建平台账户时失败。
-- ON CONFLICT 保证对已手工补齐的库可重复执行。
INSERT INTO chart_of_accounts (subject, type, normal_side, description) VALUES
  ('BANK_SETTLEMENT',        'asset',   'D', '银行/托管结算户'),
  ('PLATFORM_PROMO_EXPENSE', 'expense', 'D', '平台赠金成本')
ON CONFLICT (subject) DO NOTHING;
