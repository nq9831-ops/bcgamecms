BEGIN;

CREATE TABLE lobby_categories (
  id         text PRIMARY KEY,
  tenant_id  text NOT NULL,
  name       text NOT NULL,
  sort       integer NOT NULL DEFAULT 0,
  status     smallint NOT NULL DEFAULT 1
);

CREATE TABLE lobby_games (
  id          text PRIMARY KEY,
  tenant_id   text NOT NULL,
  category_id text NOT NULL,
  name        text NOT NULL,
  description text NOT NULL DEFAULT '',
  cover_url   text NOT NULL DEFAULT '',
  provider    text NOT NULL DEFAULT '',
  status      smallint NOT NULL DEFAULT 1,
  popularity  bigint NOT NULL DEFAULT 0,
  created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE lobby_banners (
  id         text PRIMARY KEY,
  tenant_id  text NOT NULL,
  title      text NOT NULL,
  image_url  text NOT NULL,
  link_url   text NOT NULL DEFAULT '',
  sort       integer NOT NULL DEFAULT 0,
  status     smallint NOT NULL DEFAULT 1,
  start_at   timestamptz,
  end_at     timestamptz
);

CREATE INDEX idx_lobby_categories_tenant ON lobby_categories (tenant_id, status, sort, id);
CREATE INDEX idx_lobby_games_catalog ON lobby_games (tenant_id, status, category_id, popularity DESC, id DESC);
CREATE INDEX idx_lobby_banners_active ON lobby_banners (tenant_id, status, sort, id);

COMMIT;
