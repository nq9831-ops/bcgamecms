BEGIN;
ALTER TABLE inapp_messages ADD COLUMN IF NOT EXISTS event_id text;
ALTER TABLE inapp_messages ADD COLUMN IF NOT EXISTS payload jsonb NOT NULL DEFAULT '{}'::jsonb;

-- Before the tenant/event unique index, legacy rows could share an event ID
-- when their template or recipient differed. Keep the first row's ID and
-- deterministically namespace the remaining rows. The suffix loop also avoids
-- collisions with IDs that already existed in the legacy table.
DO $$
DECLARE
    legacy_row record;
    suffix integer;
    candidate text;
BEGIN
    FOR legacy_row IN
        SELECT id, tenant_id, event_id, template_code
        FROM (
            SELECT id, tenant_id, event_id, template_code,
                   row_number() OVER (PARTITION BY tenant_id, event_id ORDER BY id) AS duplicate_number
            FROM inapp_messages
            WHERE event_id <> ''
        ) ranked
        WHERE duplicate_number > 1
        ORDER BY tenant_id, event_id, id
    LOOP
        suffix := 0;
        LOOP
            candidate := legacy_row.event_id || ':legacy:' || legacy_row.template_code || ':' ||
                         legacy_row.id || ':' || suffix::text;
            EXIT WHEN NOT EXISTS (
                SELECT 1 FROM inapp_messages
                WHERE tenant_id = legacy_row.tenant_id AND event_id = candidate
            );
            suffix := suffix + 1;
        END LOOP;
        UPDATE inapp_messages SET event_id = candidate WHERE id = legacy_row.id;
    END LOOP;
END
$$;

CREATE UNIQUE INDEX IF NOT EXISTS uq_inapp_tenant_event
  ON inapp_messages (tenant_id, event_id) WHERE event_id <> '';
COMMIT;
