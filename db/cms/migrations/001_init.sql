BEGIN;

CREATE TABLE content_items (
  id              text PRIMARY KEY,
  tenant_id       text NOT NULL,
  type            text NOT NULL CHECK (type IN ('banner','announcement','popup','placement','landing','legal')),
  slot            text,
  status          smallint NOT NULL CHECK (status BETWEEN 1 AND 6),
  priority        int NOT NULL DEFAULT 100,
  weight          int NOT NULL DEFAULT 100,
  audience        jsonb NOT NULL DEFAULT '{}',
  schedule        jsonb NOT NULL,
  current_version int NOT NULL DEFAULT 1,
  created_by      text NOT NULL,
  approved_at     timestamptz,
  created_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX content_items_slot_idx ON content_items (tenant_id, type, status, slot);

CREATE TABLE content_versions (
  content_id text NOT NULL REFERENCES content_items(id),
  version    int NOT NULL,
  locale     text NOT NULL,
  payload    jsonb NOT NULL,
  status     smallint NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (content_id, version, locale)
);

CREATE TABLE placements (
  id         text PRIMARY KEY,
  tenant_id  text NOT NULL,
  slot       text NOT NULL,
  content_id text NOT NULL REFERENCES content_items(id),
  sort_order int NOT NULL,
  start_at   timestamptz,
  end_at     timestamptz
);
CREATE INDEX placements_slot_idx ON placements (tenant_id, slot, sort_order);

CREATE TABLE media_assets (
  id          text PRIMARY KEY,
  tenant_id   text NOT NULL,
  kind        text NOT NULL CHECK (kind IN ('image','video','file')),
  mime        text NOT NULL,
  size_bytes  bigint NOT NULL,
  width       int,
  height      int,
  checksum    text NOT NULL,
  storage_key text NOT NULL,
  cdn_url     text,
  status      smallint NOT NULL CHECK (status BETWEEN 1 AND 4),
  uploaded_by text,
  created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX media_assets_checksum_idx ON media_assets (tenant_id, checksum);

CREATE TABLE legal_documents (
  id           text PRIMARY KEY,
  tenant_id    text NOT NULL,
  kind         text NOT NULL CHECK (kind IN ('terms','privacy','rg','license')),
  locale       text NOT NULL,
  version      text NOT NULL,
  body_md      text NOT NULL,
  effective_at timestamptz NOT NULL,
  archived_at  timestamptz,
  UNIQUE (tenant_id, kind, locale, version)
);

CREATE TABLE legal_consents (
  id           bigserial PRIMARY KEY,
  tenant_id    text NOT NULL,
  user_id      text NOT NULL,
  doc_id       text NOT NULL,
  version      text NOT NULL,
  consented_at timestamptz NOT NULL DEFAULT now(),
  ip           inet,
  ua           text
);
CREATE INDEX legal_consents_user_idx ON legal_consents (tenant_id, user_id, doc_id);

CREATE TABLE content_impressions (
  id         bigserial PRIMARY KEY,
  tenant_id  text NOT NULL,
  user_id    text NOT NULL,
  content_id text NOT NULL,
  action     text NOT NULL CHECK (action IN ('impression','click','close')),
  day        date NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, user_id, content_id, action, day)
);
CREATE INDEX content_impressions_daily ON content_impressions (tenant_id, user_id, day);

CREATE TABLE content_snooze (
  tenant_id     text NOT NULL,
  user_id       text NOT NULL,
  content_id    text NOT NULL,
  snoozed_until timestamptz NOT NULL,
  PRIMARY KEY (tenant_id, user_id, content_id)
);

COMMIT;
