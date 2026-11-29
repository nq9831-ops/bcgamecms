BEGIN;
CREATE INDEX IF NOT EXISTS idx_recon_entries_open_aging
  ON recon_entries (tenant_id, match_result, created_at)
  WHERE closed_at IS NULL AND match_result <> 'matched';
COMMIT;
