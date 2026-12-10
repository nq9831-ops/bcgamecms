-- BOB-025 / W56: make supplement requests idempotent by the mandatory ticket.
-- Only executed supplements participate; a rejected/pending one may be retried.
BEGIN;

CREATE UNIQUE INDEX IF NOT EXISTS bet_adjustment_supplement_ticket
  ON bet_adjustments (tenant_id, related_ticket)
  WHERE type = 'supplement' AND status = 2 AND related_ticket IS NOT NULL;

COMMIT;
