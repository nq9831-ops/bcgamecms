BEGIN;

ALTER TABLE event_outbox
    ADD COLUMN locked_until timestamptz,
    ADD COLUMN locked_by text;

ALTER TABLE event_outbox DROP CONSTRAINT event_outbox_status_check;
ALTER TABLE event_outbox ADD CONSTRAINT event_outbox_status_check
    CHECK (status IN ('pending', 'processing', 'done', 'dead'));

DROP INDEX event_outbox_dispatch_idx;
CREATE INDEX event_outbox_dispatch_pending_idx ON event_outbox (next_retry_at, created_at)
    WHERE status = 'pending';
CREATE INDEX event_outbox_dispatch_processing_idx ON event_outbox (locked_until, created_at)
    WHERE status = 'processing';

COMMIT;
