-- 007_game_catalog.sql — M7-W42 unified game catalog and operational switches.
-- The connection search_path selects the game schema.

BEGIN;

CREATE TABLE game_catalog (
  tenant_id      text NOT NULL CHECK (tenant_id <> ''),
  game_id        text NOT NULL CHECK (game_id <> ''),
  name           text NOT NULL CHECK (name <> ''),
  category       text NOT NULL CHECK (category <> ''),
  status         text NOT NULL DEFAULT 'ACTIVE' CHECK (status IN ('ACTIVE', 'MAINTENANCE', 'DISABLED')),
  display_enabled boolean NOT NULL DEFAULT true,
  accepting_bets boolean NOT NULL DEFAULT true,
  rule_version   text NOT NULL CHECK (rule_version <> ''),
  asset_key      text NOT NULL CHECK (asset_key <> ''),
  cover_url      text NOT NULL DEFAULT '',
  icon_url       text NOT NULL DEFAULT '',
  hero_url       text NOT NULL DEFAULT '',
  description    text NOT NULL DEFAULT '',
  provider       text NOT NULL DEFAULT '自研',
  category_id    text NOT NULL DEFAULT '',
  popularity     bigint NOT NULL DEFAULT 0,
  is_new         boolean NOT NULL DEFAULT false,
  sort_order     integer NOT NULL,
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, game_id),
  CHECK (display_enabled OR NOT accepting_bets)
);

CREATE INDEX idx_game_catalog_visible
  ON game_catalog (tenant_id, sort_order, game_id)
  WHERE display_enabled AND status = 'ACTIVE';

CREATE TABLE game_catalog_audit (
  id          bigserial PRIMARY KEY,
  tenant_id   text NOT NULL,
  game_id     text NOT NULL,
  action      text NOT NULL,
  actor       text NOT NULL,
  before      jsonb,
  after       jsonb,
  created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX idx_game_catalog_audit_game
  ON game_catalog_audit (tenant_id, game_id, id DESC);

CREATE FUNCTION game_catalog_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF NOT NEW.display_enabled THEN
    NEW.accepting_bets := false;
  END IF;
  IF NEW.accepting_bets AND (NOT NEW.display_enabled OR NEW.status <> 'ACTIVE') THEN
    RAISE EXCEPTION 'game must be active and visible before accepting bets';
  END IF;
  NEW.updated_at := now();
  RETURN NEW;
END;
$$;

CREATE FUNCTION game_catalog_audit_trigger() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
  audit_action text;
  audit_actor text;
BEGIN
  audit_actor := NULLIF(current_setting('bcgame.catalog_actor', true), '');
  IF audit_actor IS NULL THEN
    audit_actor := 'system';
  END IF;
  IF TG_OP = 'INSERT' THEN
    audit_action := 'seeded';
  ELSIF TG_OP = 'DELETE' THEN
    audit_action := 'deleted';
  ELSE
    IF OLD.display_enabled IS DISTINCT FROM NEW.display_enabled THEN
      audit_action := CASE WHEN NEW.display_enabled THEN 'display_enabled' ELSE 'display_disabled' END;
    ELSIF OLD.accepting_bets IS DISTINCT FROM NEW.accepting_bets THEN
      audit_action := CASE WHEN NEW.accepting_bets THEN 'accepting_enabled' ELSE 'accepting_disabled' END;
    ELSIF OLD.status IS DISTINCT FROM NEW.status THEN
      audit_action := 'status_changed';
    ELSE
      audit_action := 'updated';
    END IF;
  END IF;
  INSERT INTO game_catalog_audit (tenant_id, game_id, action, actor, before, after)
  VALUES (
    COALESCE(NEW.tenant_id, OLD.tenant_id),
    COALESCE(NEW.game_id, OLD.game_id),
    audit_action,
    audit_actor,
    CASE WHEN TG_OP = 'INSERT' THEN NULL ELSE to_jsonb(OLD) END,
    CASE WHEN TG_OP = 'DELETE' THEN NULL ELSE to_jsonb(NEW) END
  );
  RETURN COALESCE(NEW, OLD);
END;
$$;

CREATE TRIGGER game_catalog_guard_trigger
  BEFORE INSERT OR UPDATE ON game_catalog
  FOR EACH ROW EXECUTE FUNCTION game_catalog_guard();

CREATE TRIGGER game_catalog_audit_trigger_row
  AFTER INSERT OR UPDATE OR DELETE ON game_catalog
  FOR EACH ROW EXECUTE FUNCTION game_catalog_audit_trigger();

INSERT INTO game_catalog (
  tenant_id, game_id, name, category, rule_version, asset_key,
  cover_url, icon_url, hero_url, description, provider, category_id,
  popularity, is_new, sort_order
) VALUES
  ('t1', 'speed-baccarat', '极速百家乐', 'baccarat', '1.0.0', 'speed-baccarat',
   '/games/speed-baccarat/exports/speed-baccarat_cover_16x9_dark.webp',
   '/games/speed-baccarat/exports/speed-baccarat_icon_1x1.webp',
   '/games/speed-baccarat/exports/speed-baccarat_hero_16x9_dark.webp',
   '快节奏百家乐', '自研', 'cat-live', 1000, true, 10),
  ('t1', 'classic-baccarat', '经典百家乐', 'baccarat', '1.0.0', 'classic-baccarat',
   '/games/classic-baccarat/exports/classic-baccarat_cover_16x9_dark.webp',
   '/games/classic-baccarat/exports/classic-baccarat_icon_1x1.webp',
   '/games/classic-baccarat/exports/classic-baccarat_hero_16x9_dark.webp',
   '传统百家乐', '自研', 'cat-live', 900, false, 20),
  ('t1', 'lucky-baccarat', '幸运百家乐', 'baccarat', '1.0.0', 'lucky-baccarat',
   '/games/lucky-baccarat/exports/lucky-baccarat_cover_16x9_dark.webp',
   '/games/lucky-baccarat/exports/lucky-baccarat_icon_1x1.webp',
   '/games/lucky-baccarat/exports/lucky-baccarat_hero_16x9_dark.webp',
   '幸运主题百家乐', '自研', 'cat-live', 800, false, 30),
  ('t1', 'dragon-tiger', '龙虎斗', 'cards', '1.0.0', 'dragon-tiger',
   '/games/dragon-tiger/exports/dragon-tiger_cover_16x9_dark.webp',
   '/games/dragon-tiger/exports/dragon-tiger_icon_1x1.webp',
   '/games/dragon-tiger/exports/dragon-tiger_hero_16x9_dark.webp',
   '单牌龙虎对决', '自研', 'cat-live', 700, false, 40),
  ('t1', 'dice.sicbo', '骰宝', 'dice', '1.0.0', 'dice-sicbo',
   '/games/dice-sicbo/exports/dice-sicbo_cover_16x9_dark.webp',
   '/games/dice-sicbo/exports/dice-sicbo_icon_1x1.webp',
   '/games/dice-sicbo/exports/dice-sicbo_hero_16x9_dark.webp',
   '三骰宝大小单双', '自研', 'cat-dice', 600, false, 50),
  ('t1', 'canada28', '加拿大28', 'lottery', '1.0.0', 'canada28',
   '/games/canada28/exports/canada28_cover_16x9_dark.webp',
   '/games/canada28/exports/canada28_icon_1x1.webp',
   '/games/canada28/exports/canada28_hero_16x9_dark.webp',
   '数字组合开奖', '自研', 'cat-lottery', 500, false, 60),
  ('t1', 'aviator', '飞行器', 'crash', '1.0.0', 'aviator',
   '/games/aviator/exports/aviator_cover_16x9_dark.webp',
   '/games/aviator/exports/aviator_icon_1x1.webp',
   '/games/aviator/exports/aviator_hero_16x9_dark.webp',
   '起飞倍率即时游戏', '自研', 'cat-slot', 400, false, 70),
  ('t1', 'lucky-racing', '幸运赛车', 'racing', '1.0.0', 'lucky-racing',
   '/games/lucky-racing/exports/lucky-racing_cover_16x9_dark.webp',
   '/games/lucky-racing/exports/lucky-racing_icon_1x1.webp',
   '/games/lucky-racing/exports/lucky-racing_hero_16x9_dark.webp',
   '多赛道竞速', '自研', 'cat-card', 300, false, 80),
  ('t1', 'fruit-machine', '水果机', 'slots', '1.0.0', 'fruit-machine',
   '/games/fruit-machine/exports/fruit-machine_cover_16x9_dark.webp',
   '/games/fruit-machine/exports/fruit-machine_icon_1x1.webp',
   '/games/fruit-machine/exports/fruit-machine_hero_16x9_dark.webp',
   '经典水果滚轮', '自研', 'cat-slot', 200, false, 90),
  ('t1', 'mahjong', '麻将', 'board', '1.0.0', 'mahjong',
   '/games/mahjong/exports/mahjong_cover_16x9_dark.webp',
   '/games/mahjong/exports/mahjong_icon_1x1.webp',
   '/games/mahjong/exports/mahjong_hero_16x9_dark.webp',
   '麻将牌桌游戏', '自研', 'cat-board', 100, false, 100);

COMMIT;
