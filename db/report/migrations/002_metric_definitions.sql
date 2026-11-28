BEGIN;

CREATE TABLE metric_definitions (
  code          text PRIMARY KEY,
  name          text NOT NULL,
  category      text NOT NULL,
  definition    text NOT NULL,
  formula       text NOT NULL,
  source_tables text[] NOT NULL,
  owner         text NOT NULL,
  version       int NOT NULL DEFAULT 1,
  status        smallint NOT NULL DEFAULT 1,
  updated_at    timestamptz NOT NULL DEFAULT now()
);

INSERT INTO metric_definitions
  (code, name, category, definition, formula, source_tables, owner, version, status)
VALUES
  ('deposit_amount', '充值额', 'atomic', 'UTC 自然日内 status=4 且 credited_at 落在区间内的成功充值入账金额合计，按 credited_minor 计；多币种必须显式指定币种，不折算。', 'SUM(credited_minor)', ARRAY['deposit_orders'], 'w09', 1, 1),
  ('deposit_count', '充值笔数', 'atomic', 'UTC 自然日内 status=4 且 credited_at 落在区间内的成功充值订单笔数；多币种必须显式指定币种，不折算。', 'COUNT(*)', ARRAY['deposit_orders'], 'w09', 1, 1),
  ('withdrawal_amount', '提现额', 'atomic', 'UTC 自然日内 status=5 且 paid_at 落在区间内的成功打款金额合计，按 amount_minor 计，不扣 fee_minor；多币种必须显式指定币种，不折算。', 'SUM(amount_minor)', ARRAY['withdrawal_orders'], 'w09', 1, 1),
  ('withdrawal_count', '提现笔数', 'atomic', 'UTC 自然日内 status=5 且 paid_at 落在区间内的成功打款订单笔数；多币种必须显式指定币种，不折算。', 'COUNT(*)', ARRAY['withdrawal_orders'], 'w09', 1, 1),
  ('stake_amount', '投注额', 'atomic', 'UTC 自然日内 status IN (2,4) 且 placed_at 落在区间内的已接受注单投注金额合计，含未结算，按 total_stake_minor 计；多币种必须显式指定币种，不折算。', 'SUM(total_stake_minor) FILTER (WHERE status IN (2,4))', ARRAY['bets'], 'w09', 1, 1),
  ('settled_stake_amount', '已结算投注额', 'atomic', 'UTC 自然日内 status=4 且 settled_at 落在区间内的已结算注单投注金额合计，按 total_stake_minor 计；多币种必须显式指定币种，不折算。', 'SUM(total_stake_minor) FILTER (WHERE status = 4)', ARRAY['bets'], 'w09', 1, 1),
  ('payout_amount', '派彩', 'atomic', 'UTC 自然日内 status=4 且 settled_at 落在区间内的已结算注单派彩金额合计，派彩含本金，NULL 按 0；多币种必须显式指定币种，不折算。', 'SUM(COALESCE(total_payout_minor, 0))', ARRAY['bets'], 'w09', 1, 1),
  ('ggr', '账务 GGR', 'derived', '同一日报口径下已结算注单总注额减总派彩，派彩含本金，不含优惠成本，允许为负数；等于 settled_stake_amount - payout_amount。', 'settled_stake_amount - payout_amount', ARRAY['bets'], 'w09', 1, 1),
  ('net_deposit', '净充值', 'derived', '同一日报口径下成功充值入账金额减成功打款金额；等于 deposit_amount - withdrawal_amount。', 'deposit_amount - withdrawal_amount', ARRAY['deposit_orders', 'withdrawal_orders'], 'w09', 1, 1);

COMMIT;
