BEGIN;

-- Integrity checks and notification fanout both use settled-at with placed-at
-- fallback; expression indexes preserve that exact semantic.
CREATE INDEX IF NOT EXISTS idx_bet_integrity_effective
  ON bets (tenant_id, COALESCE(settled_at, placed_at), id)
  WHERE status = 4;
CREATE INDEX IF NOT EXISTS idx_bet_fanout_effective
  ON bets (COALESCE(settled_at, placed_at), id)
  WHERE status = 4;

COMMIT;
