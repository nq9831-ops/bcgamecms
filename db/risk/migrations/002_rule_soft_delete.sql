BEGIN;
ALTER TABLE risk_rules ADD COLUMN deleted_at timestamptz;
CREATE INDEX risk_rules_active_idx ON risk_rules (tenant_id, scene, deleted_at);
COMMIT;
