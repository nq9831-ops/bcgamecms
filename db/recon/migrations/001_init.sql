-- Recon batches and entries live in the connection's search_path schema.
BEGIN;

CREATE TABLE recon_batches (
  id          text PRIMARY KEY,
  tenant_id   text NOT NULL,
  biz_date    date NOT NULL,
  channel_id  text NOT NULL,
  type        text NOT NULL,
  file_name   text NOT NULL,
  file_hash   text NOT NULL,
  row_count   int NOT NULL DEFAULT 0,
  total_minor bigint NOT NULL DEFAULT 0,
  status      smallint NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now(),
  finished_at timestamptz,
  UNIQUE (tenant_id, biz_date, channel_id, type)
);

CREATE TABLE recon_entries (
  id                    bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  tenant_id             text NOT NULL,
  batch_id              text NOT NULL REFERENCES recon_batches(id),
  platform_order_id     text,
  channel_order_id      text,
  platform_amount_minor bigint CHECK (platform_amount_minor >= 0),
  channel_amount_minor  bigint CHECK (channel_amount_minor >= 0),
  currency              text NOT NULL,
  direction             text NOT NULL CHECK (direction IN ('in', 'out')),
  match_result          text NOT NULL CHECK (match_result IN ('matched', 'platform_only', 'amount_mismatch', 'channel_only')),
  deposit_diff_id       bigint,
  created_at            timestamptz NOT NULL DEFAULT now(),
  closed_at             timestamptz,
  closed_by             text,
  resolution            text
);

CREATE UNIQUE INDEX uq_recon_entry_channel
  ON recon_entries (batch_id, channel_order_id)
  WHERE channel_order_id IS NOT NULL;
CREATE UNIQUE INDEX uq_recon_entry_platform
  ON recon_entries (batch_id, platform_order_id)
  WHERE platform_order_id IS NOT NULL;
CREATE INDEX idx_recon_entries_result
  ON recon_entries (tenant_id, batch_id, match_result);

COMMIT;
