-- 007_usdt_chain.sql — USDT TRC20 自建收款（离线地址池）
-- 单一事实来源：28_数据库设计总纲.md §8.7
-- 平台不持私钥：地址由离线工具/硬件钱包生成后导入，本域只存地址与链上事实。
-- 入账仍走 deposit_orders + ProcessCallback 唯一路径，本迁移不新增第二套充值。

BEGIN;

-- 收款地址池。地址一次性绑定订单，关单后不回收复用，避免归属歧义。
-- 同一条链的地址只能归属一个租户。链名小写，Base58 地址区分大小写。
CREATE TABLE deposit_addresses (
  id            text PRIMARY KEY,
  tenant_id     text NOT NULL,
  chain         text NOT NULL,                  -- trc20
  address       text NOT NULL,
  status        smallint NOT NULL DEFAULT 1,    -- 1空闲 2已绑定 3已收款 4停用
  order_id      text,
  assigned_at   timestamptz,
  source_ref    text,                           -- 离线生成批次/序号，仅追溯
  created_at    timestamptz NOT NULL DEFAULT now(),
  -- 与 Go strings.TrimSpace 使用相同的 Unicode White_Space 字符集。
  CHECK (chain <> '' AND chain = lower(btrim(chain,
    U&'\0009\000a\000b\000c\000d\0020\0085\00a0\1680\2000\2001\2002\2003\2004\2005\2006\2007\2008\2009\200a\2028\2029\202f\205f\3000'))),
  CHECK (address <> '' AND address = btrim(address,
    U&'\0009\000a\000b\000c\000d\0020\0085\00a0\1680\2000\2001\2002\2003\2004\2005\2006\2007\2008\2009\200a\2028\2029\202f\205f\3000')),
  UNIQUE (chain, address)
);
CREATE INDEX idx_deposit_address_free
  ON deposit_addresses (tenant_id, chain, status) WHERE status = 1;
CREATE UNIQUE INDEX uq_deposit_address_order
  ON deposit_addresses (order_id) WHERE order_id IS NOT NULL;

-- 链上事实。一笔 tx 可含多条 Transfer，唯一键必须带 log_index。
CREATE TABLE chain_transfers (
  id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  tenant_id      text NOT NULL,
  chain          text NOT NULL,
  address        text NOT NULL,
  txid           text NOT NULL,
  log_index      integer NOT NULL DEFAULT 0,
  block_number   bigint NOT NULL,
  block_hash     text,
  from_address   text,
  contract       text NOT NULL,
  amount_minor   bigint NOT NULL CHECK (amount_minor > 0),
  currency       text NOT NULL,
  confirmed      boolean NOT NULL DEFAULT false,
  first_seen_at  timestamptz NOT NULL DEFAULT now(),
  confirmed_at   timestamptz,
  UNIQUE (chain, txid, log_index)
);
CREATE INDEX idx_chain_transfers_address
  ON chain_transfers (tenant_id, chain, address, block_number);

-- 扫描游标按链维度持久化：全局区块游标顺序扫块，只记录命中地址池的转账。
-- TRC20 转账是合约调用，原生交易列表的 to 是合约地址，按地址轮询会漏掉全部充值。
CREATE TABLE chain_scan_cursors (
  tenant_id       text NOT NULL,
  chain           text NOT NULL,
  last_block      bigint NOT NULL DEFAULT 0,
  last_block_hash text,
  updated_at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, chain)
);

COMMIT;
