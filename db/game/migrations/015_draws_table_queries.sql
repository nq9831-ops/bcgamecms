BEGIN;

-- Current/active draw lookups filter by table before ordering and limiting.
CREATE INDEX idx_draws_tenant_table_created
  ON draws (tenant_id, table_id, created_at DESC, id DESC);

-- Bead-road pages are bounded per table rather than per tenant.
CREATE INDEX idx_draws_tenant_table_round
  ON draws (tenant_id, table_id, round_no DESC, id DESC);

COMMIT;
