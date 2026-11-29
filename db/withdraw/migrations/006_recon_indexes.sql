BEGIN;

-- Reconciliation and notification fanout share the terminal effective time.
CREATE INDEX IF NOT EXISTS idx_withdraw_recon_refs
  ON withdrawal_orders (tenant_id, payout_channel, payout_ref, id)
  WHERE status IN (3, 4);
CREATE INDEX IF NOT EXISTS idx_withdraw_integrity_effective
  ON withdrawal_orders (tenant_id, COALESCE(paid_at, created_at), id)
  WHERE status = 5;
CREATE INDEX IF NOT EXISTS idx_withdraw_fanout_effective
  ON withdrawal_orders (COALESCE(paid_at, created_at), id)
  WHERE status IN (5, 7);
CREATE INDEX IF NOT EXISTS idx_withdraw_recon_effective
  ON withdrawal_orders (tenant_id, payout_channel, COALESCE(paid_at, created_at), id)
  WHERE status IN (3, 4);

COMMIT;
