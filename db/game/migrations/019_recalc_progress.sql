-- BOB-045 / W57: resumable batch recalc progress cursor.
BEGIN;

CREATE TABLE IF NOT EXISTS recalc_batch_progress (
  batch_id   text PRIMARY KEY,
  tenant_id  text NOT NULL,
  round_id   text NOT NULL,
  reason_code text NOT NULL DEFAULT '',
  rule_version text NOT NULL DEFAULT '',
  last_bet_id text NOT NULL DEFAULT '',
  processed  int NOT NULL DEFAULT 0,
  canceled   boolean NOT NULL DEFAULT false,
  done       boolean NOT NULL DEFAULT false,
  updated_at timestamptz NOT NULL DEFAULT now()
);

COMMIT;
