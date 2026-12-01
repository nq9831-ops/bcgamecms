BEGIN;

-- The order lock serializes allocation of confirmed events to a receipt or a diff.
-- Preserve the posting payload independently of later changes to order/chain rows.
CREATE TABLE trc20_deposit_receipts (
  order_id         text PRIMARY KEY REFERENCES deposit_orders(id),
  tenant_id        text NOT NULL,
  channel_id       text NOT NULL,
  channel_order_id text NOT NULL UNIQUE CHECK (channel_order_id = 'trc20:' || order_id),
  user_id          text NOT NULL,
  currency         text NOT NULL CHECK (currency = 'USDT'),
  address          text NOT NULL,
  amount_minor     bigint NOT NULL CHECK (amount_minor > 0),
  received_minor   bigint NOT NULL CHECK (received_minor > 0),
  credit_minor     bigint NOT NULL CHECK (
    (received_minor = amount_minor AND credit_minor BETWEEN 1 AND amount_minor)
    OR (received_minor <> amount_minor AND credit_minor = 0)),
  created_at       timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE trc20_receipt_transfers (
  chain        text NOT NULL CHECK (chain = 'trc20'),
  txid         text NOT NULL,
  log_index    integer NOT NULL,
  order_id     text NOT NULL REFERENCES trc20_deposit_receipts(order_id),
  amount_minor bigint NOT NULL CHECK (amount_minor > 0),
  PRIMARY KEY (chain, txid, log_index),
  FOREIGN KEY (chain, txid, log_index) REFERENCES chain_transfers(chain, txid, log_index)
);

CREATE FUNCTION reject_trc20_receipt_mutation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'TRC20 receipts and their consumed transfers are immutable';
END;
$$;
CREATE TRIGGER trc20_receipt_immutable BEFORE UPDATE OR DELETE ON trc20_deposit_receipts
  FOR EACH ROW EXECUTE FUNCTION reject_trc20_receipt_mutation();
CREATE TRIGGER trc20_receipt_transfer_immutable BEFORE UPDATE OR DELETE ON trc20_receipt_transfers
  FOR EACH ROW EXECUTE FUNCTION reject_trc20_receipt_mutation();

-- Transfers are inserted first, before the receipt seals the set. The order
-- lock also serializes database writers that bypass the application helper.
ALTER TABLE trc20_receipt_transfers ALTER CONSTRAINT trc20_receipt_transfers_order_id_fkey
  DEFERRABLE INITIALLY DEFERRED;
CREATE INDEX idx_trc20_receipt_transfers_order ON trc20_receipt_transfers (order_id);
CREATE FUNCTION guard_trc20_receipt_transfer_insert() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM 1 FROM deposit_orders WHERE id=NEW.order_id FOR UPDATE;
  IF EXISTS (SELECT 1 FROM trc20_deposit_receipts WHERE order_id=NEW.order_id) THEN
    RAISE EXCEPTION 'TRC20 receipt transfer set is already frozen';
  END IF;
  RETURN NEW;
END;
$$;
CREATE TRIGGER trc20_guard_transfer_insert BEFORE INSERT ON trc20_receipt_transfers
  FOR EACH ROW EXECUTE FUNCTION guard_trc20_receipt_transfer_insert();

CREATE FUNCTION validate_trc20_receipt_total() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM 1 FROM deposit_orders WHERE id=NEW.order_id FOR UPDATE;
  IF (SELECT COALESCE(sum(amount_minor),0) FROM trc20_receipt_transfers WHERE order_id=NEW.order_id)
      <> NEW.received_minor THEN
    RAISE EXCEPTION 'TRC20 receipt total does not match its transfers';
  END IF;
  RETURN NEW;
END;
$$;
CREATE TRIGGER trc20_validate_receipt BEFORE INSERT ON trc20_deposit_receipts
  FOR EACH ROW EXECUTE FUNCTION validate_trc20_receipt_total();

-- Event-level differences coexist with the original order-level mismatch.
ALTER TABLE deposit_diffs
  ADD COLUMN chain text,
  ADD COLUMN txid text,
  ADD COLUMN log_index integer,
  ADD COLUMN chain_reason text,
  ADD CHECK (num_nonnulls(chain, txid, log_index, chain_reason) IN (0, 4)),
  ADD FOREIGN KEY (chain, txid, log_index) REFERENCES chain_transfers(chain, txid, log_index);
DROP INDEX uq_deposit_diff_order;
CREATE UNIQUE INDEX uq_deposit_diff_order ON deposit_diffs (tenant_id, order_id, type)
  WHERE order_id IS NOT NULL AND chain IS NULL;
CREATE UNIQUE INDEX uq_deposit_diff_transfer ON deposit_diffs (chain, txid, log_index)
  WHERE chain IS NOT NULL;

COMMIT;
