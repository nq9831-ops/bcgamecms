BEGIN;

CREATE TABLE IF NOT EXISTS withdraw_methods (
  id          text PRIMARY KEY,
  tenant_id   text NOT NULL,
  code        text NOT NULL,
  name        text NOT NULL,
  method      text NOT NULL CHECK (method IN ('bank','alipay','wechat','usdt')),
  currency    text NOT NULL,
  min_minor   bigint NOT NULL CHECK (min_minor > 0),
  max_minor   bigint NOT NULL,
  fee_bp      integer NOT NULL DEFAULT 0 CHECK (fee_bp BETWEEN 0 AND 10000),
  fee_minor   bigint NOT NULL DEFAULT 0 CHECK (fee_minor >= 0),
  eta_minutes integer NOT NULL DEFAULT 0 CHECK (eta_minutes >= 0),
  status      smallint NOT NULL DEFAULT 1 CHECK (status IN (1,2,3)),
  created_at  timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, currency, code),
  CHECK (max_minor >= min_minor)
);

INSERT INTO withdraw_methods
  (id,tenant_id,code,name,method,currency,min_minor,max_minor,fee_bp,fee_minor,eta_minutes,status)
VALUES
  ('wm-bank-cny','t1','bank','银行卡','bank','CNY',100,100000000,0,0,30,1),
  ('wm-alipay-cny','t1','alipay','支付宝','alipay','CNY',100,50000000,0,0,5,1),
  ('wm-wechat-cny','t1','wechat','微信','wechat','CNY',100,50000000,0,0,5,1),
  ('wm-usdt-cny','t1','usdt','USDT','usdt','CNY',100,100000000,0,0,10,1)
ON CONFLICT (id) DO NOTHING;

COMMIT;
