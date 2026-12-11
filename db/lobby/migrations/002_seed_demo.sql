BEGIN;

INSERT INTO lobby_categories (id, tenant_id, name, sort) VALUES
  ('cat-live', 't1', '真人', 1),
  ('cat-slot', 't1', '电子', 2),
  ('cat-card', 't1', '棋牌', 3)
ON CONFLICT (id) DO NOTHING;

INSERT INTO lobby_games (id, tenant_id, category_id, name, description, cover_url, provider, popularity) VALUES
  ('speed-baccarat', 't1', 'cat-live', '极速百家乐', '快节奏真人百家乐', '/games/speed-baccarat/cover.webp', 'Evolution', 1000),
  ('classic-baccarat', 't1', 'cat-live', '经典百家乐', '传统真人百家乐体验', '/games/classic-baccarat/cover.webp', 'Playtech', 900),
  ('lucky-baccarat', 't1', 'cat-live', '幸运百家乐', '幸运加倍的真人百家乐', '/games/lucky-baccarat/cover.webp', 'Asia Gaming', 800),
  ('dragon-tiger', 't1', 'cat-live', '龙虎斗', '简洁刺激的真人牌桌', '/games/dragon-tiger/cover.webp', 'WM Casino', 700),
  ('aviator', 't1', 'cat-slot', '飞艇', '随时起飞的即时胜负游戏', '/games/aviator/cover.webp', 'Spribe', 600),
  ('fruit-machine', 't1', 'cat-slot', '水果机', '经典水果主题电子游戏', '/games/fruit-machine/cover.webp', 'JDB', 500),
  ('lucky-racing', 't1', 'cat-card', '幸运赛车', '多赛道竞速体验', '/games/lucky-racing/cover.webp', '自研', 400),
  ('texas-holdem', 't1', 'cat-card', '德州扑克', '经典德州扑克牌桌', '/games/texas-holdem/cover.webp', 'Playtech', 300),
  ('football-live', 't1', 'cat-card', '足球滚球', '实时赛况与滚球玩法', '/games/football-live/cover.webp', 'IM Sports', 200),
  ('deep-sea-fishing', 't1', 'cat-card', '深海捕鱼', '探索深海，收获海洋宝藏', '/games/deep-sea-fishing/cover.webp', 'JDB', 100)
ON CONFLICT (id) DO NOTHING;

-- Banner seed stays for the default legacy /v1/banners source (LOBBY_BANNER_SOURCE
-- unset). Opting into LOBBY_BANNER_SOURCE=cms switches delivery to CMS home.banner
-- content instead; the table is then only a historical/idempotent artifact.
INSERT INTO lobby_banners (id, tenant_id, title, image_url, link_url, sort) VALUES
  ('bn-first-deposit', 't1', '首存 100% 加赠，最高 ¥1,888', '/banners/first-deposit.webp', '/promo', 1),
  ('bn-baccarat-streak', 't1', '百家乐连赢挑战赛 · 每周 ¥200,000 奖池', '/banners/baccarat-streak.webp', '/promo', 2),
  ('bn-weekend-rebate', 't1', '周末返水 0.8%，流水越高返得越多', '/banners/weekend-rebate.webp', '/promo', 3)
ON CONFLICT (id) DO NOTHING;

COMMIT;
