BEGIN;

ALTER TABLE withdrawal_orders
    ADD COLUMN IF NOT EXISTS method_id text;

CREATE INDEX IF NOT EXISTS idx_withdrawal_orders_method
    ON withdrawal_orders (tenant_id, method_id);

COMMIT;
