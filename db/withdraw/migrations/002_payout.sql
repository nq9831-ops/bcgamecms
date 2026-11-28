BEGIN;

ALTER TABLE payout_attempts
  ADD COLUMN request_body bytea,
  ADD COLUMN response_body bytea,
  ADD COLUMN channel_ref text,
  ADD COLUMN updated_at timestamptz NOT NULL DEFAULT now();

ALTER TABLE payout_attempts
  ADD CONSTRAINT ck_payout_attempt_status CHECK (status IN (1, 2, 3, 4));

COMMIT;
