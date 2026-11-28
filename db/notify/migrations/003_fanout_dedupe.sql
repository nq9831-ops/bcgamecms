BEGIN;
ALTER TABLE inapp_messages ADD COLUMN IF NOT EXISTS event_id text;
ALTER TABLE inapp_messages ADD COLUMN IF NOT EXISTS payload jsonb NOT NULL DEFAULT '{}'::jsonb;
CREATE UNIQUE INDEX IF NOT EXISTS uq_inapp_tenant_event
  ON inapp_messages (tenant_id, event_id) WHERE event_id <> '';
COMMIT;
