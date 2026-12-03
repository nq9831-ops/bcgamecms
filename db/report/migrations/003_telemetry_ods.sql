BEGIN;

CREATE TABLE telemetry_schemas (
  event_name     text NOT NULL,
  schema_version int NOT NULL,
  attributes     jsonb NOT NULL,
  required       text[] NOT NULL,
  status         smallint NOT NULL DEFAULT 1,
  created_at     timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (event_name, schema_version)
);

CREATE TABLE report_ods_events (
  event_id       text NOT NULL,
  tenant_id      text NOT NULL,
  event_name     text NOT NULL,
  schema_version int NOT NULL DEFAULT 1,
  user_id        text,
  anon_id        text,
  device_id      text NOT NULL,
  session_id     text NOT NULL,
  ts_client      timestamptz NOT NULL,
  ts_server      timestamptz NOT NULL DEFAULT now(),
  page           text NOT NULL,
  module         text NOT NULL,
  platform       text NOT NULL,
  app_version    text NOT NULL,
  locale         text NOT NULL,
  currency       text NOT NULL,
  trace_id       text,
  sampled        boolean NOT NULL DEFAULT false,
  attributes     jsonb NOT NULL DEFAULT '{}',
  PRIMARY KEY (tenant_id, event_id)
);
CREATE INDEX report_ods_events_name_idx ON report_ods_events (tenant_id, event_name, ts_server);
CREATE INDEX report_ods_events_user_idx ON report_ods_events (tenant_id, user_id, ts_server);

COMMIT;
