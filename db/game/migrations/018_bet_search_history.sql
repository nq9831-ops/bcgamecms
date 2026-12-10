-- BOB-006 / W55: admin bet-search audit trail. Records search *criteria* only,
-- never bet amounts or other sensitive result values.
BEGIN;

CREATE TABLE IF NOT EXISTS bet_search_history (
  id          bigserial PRIMARY KEY,
  tenant_id   text NOT NULL,
  actor_id    text NOT NULL,
  criteria    jsonb NOT NULL,
  result_count int NOT NULL DEFAULT 0,
  created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX bet_search_history_actor_idx ON bet_search_history (tenant_id, actor_id, created_at DESC);

COMMIT;
