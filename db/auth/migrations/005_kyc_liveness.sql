-- 005_kyc_liveness.sql — Persist explicit liveness/face provider outcomes.
-- Manual review is represented separately from scores so it cannot be
-- mistaken for an automated pass. Schema follows the connection search_path.

BEGIN;

ALTER TABLE kyc_records
  ADD COLUMN IF NOT EXISTS liveness_needs_manual boolean NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS liveness_provider text,
  ADD COLUMN IF NOT EXISTS liveness_score numeric(5,2),
  ADD COLUMN IF NOT EXISTS face_match_score numeric(5,2);

COMMIT;
