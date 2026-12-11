package lobby

import (
	"context"
	"errors"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"bcgame/internal/cms"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	lobbyTestDSN    = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
	lobbyTestSchema = "w11_lobby"
	cmsTestSchema   = "w5_lobby_cms"
)

func testDSN(t *testing.T, schema string) *pgxpool.Config {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if dsn == "" {
		dsn = lobbyTestDSN
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse DSN: %v", err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	return cfg
}

func openLobbyPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.NewWithConfig(context.Background(), testDSN(t, lobbyTestSchema))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	return pool
}

// openCMSPool provisions an isolated CMS schema for the opt-in banner source.
func openCMSPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.NewWithConfig(ctx, testDSN(t, cmsTestSchema))
	if err != nil {
		t.Fatalf("connect cms: %v", err)
	}
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+cmsTestSchema+" CASCADE; CREATE SCHEMA "+cmsTestSchema); err != nil {
		pool.Close()
		t.Fatalf("reset cms schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+cmsTestSchema+" CASCADE")
		pool.Close()
	})
	body, err := os.ReadFile("../../db/cms/migrations/001_init.sql")
	if err != nil {
		t.Fatalf("read cms migration: %v", err)
	}
	if _, err := pool.Exec(ctx, string(body)); err != nil {
		t.Fatalf("apply cms migration: %v", err)
	}
	return pool
}

func setupLobby(t *testing.T) *Store {
	t.Helper()
	pool := openLobbyPool(t)
	t.Cleanup(pool.Close)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `DROP SCHEMA IF EXISTS w11_lobby CASCADE; CREATE SCHEMA w11_lobby;`); err != nil {
		t.Fatalf("reset schema: %v", err)
	}
	for _, name := range []string{"001_init.sql", "002_seed_demo.sql", "003_game_metadata.sql", "003_game_metadata.sql", "002_seed_demo.sql"} {
		data, err := os.ReadFile("../../db/lobby/migrations/" + name)
		if err != nil {
			t.Fatalf("read migration %s: %v", name, err)
		}
		if _, err := pool.Exec(ctx, string(data)); err != nil {
			t.Fatalf("apply migration %s: %v", name, err)
		}
	}
	return NewStore(pool)
}

func TestSeedReplayAndCategories(t *testing.T) {
	s := setupLobby(t)
	ctx := context.Background()
	categories, err := s.ListCategories(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if len(categories) != 3 {
		t.Fatalf("categories = %d, want 3", len(categories))
	}
	for _, category := range categories {
		if strings.TrimSpace(category.Name) == "" {
			t.Errorf("category %s missing display name", category.ID)
		}
	}
	if !sort.SliceIsSorted(categories, func(i, j int) bool { return categories[i].Sort < categories[j].Sort }) {
		t.Fatalf("categories not sorted: %+v", categories)
	}
	games, err := s.ListGames(ctx, "t1", GameFilter{})
	if err != nil {
		t.Fatal(err)
	}
	wantIDs := []string{"speed-baccarat", "classic-baccarat", "lucky-baccarat", "dragon-tiger", "aviator", "fruit-machine", "lucky-racing", "texas-holdem", "football-live", "deep-sea-fishing"}
	var gotIDs []string
	for _, game := range games.Items {
		gotIDs = append(gotIDs, game.ID)
		if strings.TrimSpace(game.Name) == "" {
			t.Errorf("game %s missing display name", game.ID)
		}
		if game.CoverURL != "/games/"+game.ID+"/cover.webp" {
			t.Errorf("cover for %s = %q", game.ID, game.CoverURL)
		}
	}
	sort.Strings(gotIDs)
	sort.Strings(wantIDs)
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("seed ids = %v, want %v", gotIDs, wantIDs)
	}
	other, err := s.ListCategories(ctx, "t2")
	if err != nil || len(other) != 0 {
		t.Fatalf("other tenant categories = %+v, %v", other, err)
	}
}

func TestSeedDisplayNamesAreSearchable(t *testing.T) {
	s := setupLobby(t)
	ctx := context.Background()
	games, err := s.ListGames(ctx, "t1", GameFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, game := range games.Items {
		page, err := s.ListGames(ctx, "t1", GameFilter{Search: game.Name})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, got := range page.Items {
			if got.ID == game.ID {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("seed name %q did not find game %s", game.Name, game.ID)
		}
	}
}

func TestGameMetadataMigrationAddsMissingCreatedAt(t *testing.T) {
	s := setupLobby(t)
	ctx := context.Background()
	pool := openLobbyPool(t)
	defer pool.Close()
	if _, err := pool.Exec(ctx, `ALTER TABLE lobby_games DROP COLUMN created_at;`); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("../../db/lobby/migrations/003_game_metadata.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(data)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO lobby_games (id,tenant_id,category_id,name) VALUES ('legacy','t1','c','旧游戏')`); err != nil {
		t.Fatal(err)
	}
	game, err := s.GetGame(ctx, "t1", "legacy")
	if err != nil {
		t.Fatal(err)
	}
	if game.CreatedAt.IsZero() || game.CreatedAt.Location() != time.UTC || !game.IsNew {
		t.Fatalf("legacy game metadata = %+v", game)
	}
}

func TestListGamesCreatedAtAndIsNew(t *testing.T) {
	s := setupLobby(t)
	ctx := context.Background()
	pool := openLobbyPool(t)
	defer pool.Close()
	if _, err := pool.Exec(ctx, `DELETE FROM lobby_games; INSERT INTO lobby_games (id,tenant_id,category_id,name,popularity,created_at) VALUES
		('new','t1','cat-live','新游戏',20,now()-interval '1 day'),
		('old','t1','cat-live','旧游戏',10,now()-interval '31 days'),
		('other','t2','cat-live','其他租户',999,now()-interval '1 day');`); err != nil {
		t.Fatal(err)
	}
	page, err := s.ListGames(ctx, "t1", GameFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 {
		t.Fatalf("games = %+v, want two tenant games", page.Items)
	}
	byID := make(map[string]Game, len(page.Items))
	for _, game := range page.Items {
		byID[game.ID] = game
		if game.CreatedAt.IsZero() || game.CreatedAt.Location() != time.UTC {
			t.Errorf("game %s created_at = %v, want UTC", game.ID, game.CreatedAt)
		}
		got, err := s.GetGame(ctx, "t1", game.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !got.CreatedAt.Equal(game.CreatedAt) || got.IsNew != game.IsNew {
			t.Errorf("get game %s = %+v, list = %+v", game.ID, got, game)
		}
	}
	if !byID["new"].IsNew || byID["old"].IsNew {
		t.Fatalf("is_new metadata = %+v", byID)
	}
	other, err := s.ListGames(ctx, "t2", GameFilter{})
	if err != nil || len(other.Items) != 1 || other.Items[0].ID != "other" || !other.Items[0].IsNew {
		t.Fatalf("other tenant games = %+v, %v", other, err)
	}
	if _, err := s.GetGame(ctx, "t1", "other"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross tenant get = %v", err)
	}
}

func TestListGamesPaginationAndIsolation(t *testing.T) {
	s := setupLobby(t)
	ctx := context.Background()
	pool := openLobbyPool(t)
	defer pool.Close()
	if _, err := pool.Exec(ctx, `DELETE FROM lobby_games; INSERT INTO lobby_games (id, tenant_id, category_id, name, popularity, status) VALUES
		('g1','t1','cat-live','Alpha',300,1), ('g2','t1','cat-slot','Beta',200,1),
		('g3','t1','cat-live','Gamma',200,1), ('g4','t1','cat-live','Delta',100,1),
		('g5','t1','cat-live','Epsilon',100,1), ('g6','t1','cat-live','Zeta',50,1),
		('off','t1','cat-live','Hidden',999,0), ('other','t2','cat-live','Alpha',999,1);`); err != nil {
		t.Fatal(err)
	}
	var got []string
	cursor := ""
	for {
		page, err := s.ListGames(ctx, "t1", GameFilter{Cursor: cursor, Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		for _, game := range page.Items {
			got = append(got, game.ID)
		}
		if !page.HasMore {
			break
		}
		if page.NextCursor == cursor {
			t.Fatal("cursor did not advance")
		}
		cursor = page.NextCursor
	}
	want := []string{"g1", "g3", "g2", "g5", "g4", "g6"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("paginated ids = %v, want %v", got, want)
	}
	page, err := s.ListGames(ctx, "t1", GameFilter{CategoryID: "cat-live", Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 5 {
		t.Fatalf("category filter returned %d, want 5", len(page.Items))
	}
	page, err = s.ListGames(ctx, "t2", GameFilter{})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != "other" {
		t.Fatalf("tenant isolation = %+v, %v", page, err)
	}
}

func TestListGamesNegativePopularityPagination(t *testing.T) {
	s := setupLobby(t)
	ctx := context.Background()
	pool := openLobbyPool(t)
	defer pool.Close()
	if _, err := pool.Exec(ctx, `DELETE FROM lobby_games; INSERT INTO lobby_games (id, tenant_id, category_id, name, popularity) VALUES
		('a','t1','c','A',-1), ('b','t1','c','B',-1), ('c','t1','c','C',-2);`); err != nil {
		t.Fatal(err)
	}
	var got []string
	cursor := ""
	for {
		page, err := s.ListGames(ctx, "t1", GameFilter{Cursor: cursor, Limit: 1})
		if err != nil {
			t.Fatal(err)
		}
		for _, game := range page.Items {
			got = append(got, game.ID)
		}
		if !page.HasMore {
			break
		}
		cursor = page.NextCursor
	}
	if !reflect.DeepEqual(got, []string{"b", "a", "c"}) {
		t.Fatalf("negative popularity pages = %v", got)
	}
}

func TestListGamesSearchEscapesWildcards(t *testing.T) {
	s := setupLobby(t)
	ctx := context.Background()
	pool := openLobbyPool(t)
	defer pool.Close()
	if _, err := pool.Exec(ctx, `DELETE FROM lobby_games; INSERT INTO lobby_games (id, tenant_id, category_id, name) VALUES
		('literal','t1','c','100%_Real'), ('plain','t1','c','100XXReal'), ('chinese','t1','c','极速百家乐');`); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]string{"%_": "literal", "极速": "chinese", "missing": ""} {
		page, err := s.ListGames(ctx, "t1", GameFilter{Search: query})
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if len(page.Items) > 0 {
			got = page.Items[0].ID
		}
		if got != want {
			t.Errorf("search %q = %q, want %q", query, got, want)
		}
	}
}

func TestListBannersLegacySource(t *testing.T) {
	s := setupLobby(t)
	ctx := context.Background()
	pool := openLobbyPool(t)
	defer pool.Close()
	// 默认（未设置 LOBBY_BANNER_SOURCE）仍读取历史 lobby_banners 数据。
	t.Setenv(BannerSourceEnv, "")
	if _, err := pool.Exec(ctx, `DELETE FROM lobby_banners; INSERT INTO lobby_banners (id, tenant_id, title, image_url, sort, status, start_at, end_at) VALUES
		('active','t1','Active','/banners/active.webp',2,1,'2026-11-29T00:00:00Z','2026-11-29T02:00:00Z'),
		('open','t1','Open','/banners/open.webp',1,1,NULL,NULL),
		('future','t1','Future','/banners/future.webp',0,1,'2026-11-30T00:00:00Z',NULL),
		('expired','t1','Expired','/banners/expired.webp',0,1,NULL,'2026-11-28T00:00:00Z'),
		('off','t1','Off','/banners/off.webp',0,0,NULL,NULL),
		('other','t2','Other','/banners/other.webp',0,1,NULL,NULL);`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 29, 1, 0, 0, 0, time.UTC)
	banners, err := s.ListBanners(ctx, "t1", now)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, banner := range banners {
		ids = append(ids, banner.ID)
	}
	if !reflect.DeepEqual(ids, []string{"open", "active"}) {
		t.Fatalf("banners = %v, want %v", ids, []string{"open", "active"})
	}
	if banners[1].StartAt == nil || !banners[1].StartAt.Equal(now.Add(-time.Hour)) || banners[1].StartAt.Location() != time.UTC || banners[1].EndAt == nil || banners[1].EndAt.Location() != time.UTC {
		t.Fatalf("banner times = %+v", banners[1])
	}
}

func TestListBannersCMSSource(t *testing.T) {
	ctx := context.Background()
	setupLobby(t) // reset schema so legacy rows cannot leak into the CMS path
	cmsPool := openCMSPool(t)
	cmsCfg := cms.DefaultConfig()
	cmsCfg.Schema = cmsTestSchema
	store, err := cms.NewStore(cmsPool, cmsCfg)
	if err != nil {
		t.Fatal(err)
	}
	// Two published banners in priority order plus one non-banner item: only
	// home.banner banners should reach the carousel.
	rows := []struct {
		id, payload string
		priority    int
		typ         cms.ContentType
	}{
		{"cms-second", `{"blocks":[{"type":"text","value":"Second"},{"type":"image","url":"/cms/second.webp"},{"type":"button","url":"/promo/second"}]}`, 10, cms.TypeBanner},
		{"cms-first", `{"title":"First","image_url":"/cms/first.webp","link":"/promo/first"}`, 20, cms.TypeBanner},
		{"cms-news", `{"title":"News"}`, 30, cms.TypeAnnouncement},
	}
	for _, row := range rows {
		if _, err := cmsPool.Exec(ctx, `INSERT INTO content_items (id,tenant_id,type,slot,status,priority,schedule,created_by)
			VALUES ($1,'t1',$2,'home.banner',$3,$4,'{}'::jsonb,'test')`, row.id, row.typ, cms.ContentPublished, row.priority); err != nil {
			t.Fatal(err)
		}
		if _, err := cmsPool.Exec(ctx, `INSERT INTO content_versions (content_id,version,locale,payload,status)
			VALUES ($1,1,'zh-CN',$2::jsonb,$3)`, row.id, row.payload, cms.ContentPublished); err != nil {
			t.Fatal(err)
		}
	}
	s := NewStoreWithBannerProvider(openLobbyPool(t), NewCMSBannerProvider(store, "zh-CN"))
	t.Setenv(BannerSourceEnv, "cms")
	banners, err := s.ListBanners(ctx, "t1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(banners) != 2 || banners[0].ID != "cms-first" || banners[1].ID != "cms-second" {
		t.Fatalf("cms banners = %+v", banners)
	}
	if banners[0].Title != "First" || banners[0].ImageURL != "/cms/first.webp" || banners[0].LinkURL != "/promo/first" {
		t.Fatalf("flat cms payload = %+v", banners[0])
	}
	if banners[1].Title != "Second" || banners[1].LinkURL != "/promo/second" || banners[1].Sort != 1 {
		t.Fatalf("block cms payload = %+v", banners[1])
	}

	// Explicit legacy must ignore the injected CMS provider: it returns the
	// seeded lobby_banners rows, never the cms-* items from the provider.
	t.Setenv(BannerSourceEnv, "legacy")
	legacy, err := s.ListBanners(ctx, "t1", time.Now())
	if err != nil || len(legacy) == 0 {
		t.Fatalf("legacy source = %+v, %v; want seeded banners", legacy, err)
	}
	for _, b := range legacy {
		if len(b.ID) >= 4 && b.ID[:4] == "cms-" {
			t.Fatalf("legacy source leaked CMS provider item %q", b.ID)
		}
	}
}

func TestGetGame(t *testing.T) {
	s := setupLobby(t)
	ctx := context.Background()
	pool := openLobbyPool(t)
	defer pool.Close()
	game, err := s.GetGame(ctx, "t1", "speed-baccarat")
	if err != nil || game.ID != "speed-baccarat" {
		t.Fatalf("get game = %+v, %v", game, err)
	}
	if _, err := s.GetGame(ctx, "t2", "speed-baccarat"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross tenant get = %v", err)
	}
	if _, err := s.GetGame(ctx, "t1", "absent"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing get = %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE lobby_games SET status=0 WHERE id='speed-baccarat'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetGame(ctx, "t1", "speed-baccarat"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("inactive get = %v", err)
	}
}

func TestNormalizeLimit(t *testing.T) {
	for limit, want := range map[int]int{-1: 50, 0: 50, 1: 1, 200: 200, 201: 200} {
		if got := normalizeLimit(limit); got != want {
			t.Errorf("normalizeLimit(%d) = %d, want %d", limit, got, want)
		}
	}
}

func TestGameLimitDefaultsAndCursorValidation(t *testing.T) {
	s := setupLobby(t)
	if _, err := s.ListGames(context.Background(), "t1", GameFilter{Cursor: "not-base64!"}); err == nil {
		t.Fatal("invalid cursor must fail")
	}
	page, err := s.ListGames(context.Background(), "t1", GameFilter{Limit: 999})
	if err != nil || len(page.Items) != 10 {
		t.Fatalf("default/cap query = %d items, %v", len(page.Items), err)
	}
	if page.HasMore || page.NextCursor != "" {
		t.Fatalf("last page = %+v", page)
	}
}
