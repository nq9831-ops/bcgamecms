BEGIN;

-- Reconciliation matches channel/merchant references in batches and scans the
-- effective terminal timestamp. Keep both access paths inside the deposit domain.
CREATE INDEX IF NOT EXISTS idx_deposit_recon_refs
  ON deposit_orders (tenant_id, channel_id, channel_order_id, id)
  WHERE status IN (3, 4);
CREATE INDEX IF NOT EXISTS idx_deposit_integrity_effective
  ON deposit_orders (tenant_id, COALESCE(credited_at, paid_at, created_at), id)
  WHERE status = 4;
CREATE INDEX IF NOT EXISTS idx_deposit_fanout_effective
  ON deposit_orders (COALESCE(credited_at, created_at), id)
  WHERE status = 4;
CREATE INDEX IF NOT EXISTS idx_deposit_recon_effective
  ON deposit_orders (tenant_id, channel_id, COALESCE(paid_at, created_at), id)
  WHERE status IN (3, 4);

COMMIT;
