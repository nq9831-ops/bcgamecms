BEGIN;

-- W65: the frozen ODS table gains a source label so H5-assisted and CMS
-- telemetry share one table without losing provenance.
ALTER TABLE report_ods_events
  ADD COLUMN IF NOT EXISTS source text NOT NULL DEFAULT 'h5';
ALTER TABLE report_ods_events
  DROP CONSTRAINT IF EXISTS report_ods_events_source_check;
ALTER TABLE report_ods_events
  ADD CONSTRAINT report_ods_events_source_check
  CHECK (source IN ('h5', 'h5_assist', 'cms', 'server'));

-- Event definitions mirror apps/web-h5/src/lib/telemetry/schema.json and the
-- server-side whitelist in internal/report/telemetry.go. CI rejects drift.
INSERT INTO telemetry_schemas (event_name, schema_version, attributes, required, status)
VALUES
  ('bet_submit', 1, '["outcome","amount_band","product_id"]'::jsonb,
   ARRAY['event_id','event_name','schema_version','device_id','session_id','ts_client','page','module','platform','app_version','locale','currency'], 1),
  ('bet_success', 1, '["outcome","amount_band","product_id"]'::jsonb,
   ARRAY['event_id','event_name','schema_version','device_id','session_id','ts_client','page','module','platform','app_version','locale','currency'], 1),
  ('deposit_click', 1, '["channel","amount_band"]'::jsonb,
   ARRAY['event_id','event_name','schema_version','device_id','session_id','ts_client','page','module','platform','app_version','locale','currency'], 1),
  ('withdraw_click', 1, '["channel","amount_band"]'::jsonb,
   ARRAY['event_id','event_name','schema_version','device_id','session_id','ts_client','page','module','platform','app_version','locale','currency'], 1),
  ('promo_claim', 1, '["campaign_id","promo_id"]'::jsonb,
   ARRAY['event_id','event_name','schema_version','device_id','session_id','ts_client','page','module','platform','app_version','locale','currency'], 1),
  ('promo_impression', 1, '["campaign_id","promo_id"]'::jsonb,
   ARRAY['event_id','event_name','schema_version','device_id','session_id','ts_client','page','module','platform','app_version','locale','currency'], 1),
  ('kyc_submit', 1, '["kyc_step","outcome"]'::jsonb,
   ARRAY['event_id','event_name','schema_version','device_id','session_id','ts_client','page','module','platform','app_version','locale','currency'], 1),
  ('cms_content_impression', 1, '["content_id","action"]'::jsonb,
   ARRAY['event_id','event_name','schema_version','device_id','session_id','ts_client','page','module','platform','app_version','locale','currency'], 1),
  ('cms_content_click', 1, '["content_id","action"]'::jsonb,
   ARRAY['event_id','event_name','schema_version','device_id','session_id','ts_client','page','module','platform','app_version','locale','currency'], 1),
  ('cms_content_close', 1, '["content_id","action"]'::jsonb,
   ARRAY['event_id','event_name','schema_version','device_id','session_id','ts_client','page','module','platform','app_version','locale','currency'], 1)
ON CONFLICT (event_name, schema_version) DO UPDATE
  SET attributes = EXCLUDED.attributes,
      required = EXCLUDED.required,
      status = EXCLUDED.status;

COMMIT;
