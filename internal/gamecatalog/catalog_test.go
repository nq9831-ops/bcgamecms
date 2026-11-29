package gamecatalog_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"

	"bcgame/internal/gamecatalog"

	"github.com/jackc/pgx/v5/pgxpool"
)

const testDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"

func newCatalog(t *testing.T) (*gamecatalog.Store, *pgxpool.Pool, string) {
	t.Helper()
	ctx := context.Background()
	schema := fmt.Sprintf("catalog_test_%d", os.Getpid())
	admin, err := pgxpool.New(ctx, testDSN)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	t.Cleanup(admin.Close)
	if _, err := admin.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q`, schema, schema)); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE`, schema)); err != nil {
			t.Errorf("drop schema: %v", err)
		}
	})
	cfg, err := pgxpool.ParseConfig(testDSN)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connect catalog pool: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("ping postgres: %v", err)
	}
	migration, err := os.ReadFile("../../db/game/migrations/007_game_catalog.sql")
	if err != nil {
		t.Fatalf("read catalog migration: %v", err)
	}
	if _, err := pool.Exec(ctx, string(migration)); err != nil {
		t.Fatalf("apply catalog migration: %v", err)
	}
	store, err := gamecatalog.NewStore(pool, gamecatalog.Config{Schema: schema})
	if err != nil {
		t.Fatalf("new catalog: %v", err)
	}
	return store, pool, schema
}

func TestSeedsTenVisibleGamesAndAssetMappings(t *testing.T) {
	store, _, _ := newCatalog(t)
	items, err := store.ListVisible(context.Background(), "t1", gamecatalog.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"speed-baccarat", "classic-baccarat", "lucky-baccarat", "dragon-tiger", "dice.sicbo", "canada28", "aviator", "lucky-racing", "fruit-machine", "mahjong"}
	if len(items.Items) != len(want) {
		t.Fatalf("visible games = %d, want %d: %+v", len(items.Items), len(want), items.Items)
	}
	for i, id := range want {
		if items.Items[i].GameID != id {
			t.Fatalf("game[%d] = %q, want %q", i, items.Items[i].GameID, id)
		}
		if items.Items[i].RuleVersion == "" || items.Items[i].AssetKey == "" || items.Items[i].CoverURL == "" || items.Items[i].IconURL == "" || items.Items[i].HeroURL == "" {
			t.Fatalf("incomplete catalog mapping: %+v", items.Items[i])
		}
	}
	other, err := store.ListVisible(context.Background(), "t2", gamecatalog.Filter{})
	if err != nil || len(other.Items) != 0 {
		t.Fatalf("cross-tenant list = %+v, %v", other, err)
	}
}

func TestDisplayOffDisablesBettingAndWritesAudit(t *testing.T) {
	store, pool, _ := newCatalog(t)
	ctx := context.Background()
	if _, err := store.SetAccepting(ctx, "t1", "speed-baccarat", true, "ops-1"); err != nil {
		t.Fatal(err)
	}
	item, err := store.SetDisplay(ctx, "t1", "speed-baccarat", false, "ops-1")
	if err != nil {
		t.Fatal(err)
	}
	if item.DisplayEnabled || item.AcceptingBets {
		t.Fatalf("display off did not disable betting: %+v", item)
	}
	if _, err := store.GetVisible(ctx, "t1", "speed-baccarat"); !errors.Is(err, gamecatalog.ErrNotFound) {
		t.Fatalf("hidden direct lookup = %v, want ErrNotFound", err)
	}
	all, err := store.List(ctx, "t1")
	if err != nil || len(all) != 10 {
		t.Fatalf("management list = %+v, %v", all, err)
	}
	if _, err := store.SetAccepting(ctx, "t1", "speed-baccarat", true, "ops-1"); !errors.Is(err, gamecatalog.ErrHidden) {
		t.Fatalf("enable hidden betting = %v, want ErrHidden", err)
	}
	var actor, action string
	if err := pool.QueryRow(ctx, `SELECT actor, action FROM game_catalog_audit WHERE game_id='speed-baccarat' ORDER BY id DESC LIMIT 1`).Scan(&actor, &action); err != nil {
		t.Fatal(err)
	}
	if actor != "ops-1" || action != "display_disabled" {
		t.Fatalf("audit = %q/%q", actor, action)
	}
}

func TestOperationsOffRejectsAcceptanceAndIsTenantScoped(t *testing.T) {
	store, _, _ := newCatalog(t)
	ctx := context.Background()
	if _, err := store.SetAccepting(ctx, "t1", "dice.sicbo", false, "ops-1"); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckAccepting(ctx, store, "t1", "dice.sicbo"); !errors.Is(err, gamecatalog.ErrNotAccepting) {
		t.Fatalf("closed game check = %v, want ErrNotAccepting", err)
	}
	if _, err := store.SetDisplay(ctx, "t2", "dice.sicbo", false, "ops-1"); !errors.Is(err, gamecatalog.ErrNotFound) {
		t.Fatalf("cross-tenant mutation = %v, want ErrNotFound", err)
	}
	item, err := store.Get(ctx, "t1", "dice.sicbo")
	if err != nil || !item.DisplayEnabled || item.AcceptingBets {
		t.Fatalf("tenant isolation changed item: %+v, %v", item, err)
	}
	if _, err := store.SetAccepting(ctx, "t1", "dice.sicbo", true, "ops-1"); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckAccepting(ctx, store, "t1", "dice.sicbo"); err != nil {
		t.Fatalf("reopened game rejected: %v", err)
	}
}

func TestCheckAcceptingUsesConfiguredSchemaNotConnectionSearchPath(t *testing.T) {
	_, configuredPool, schema := newCatalog(t)
	ctx := context.Background()
	decoySchema := fmt.Sprintf("catalog_decoy_%d", os.Getpid())
	if _, err := configuredPool.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q`, decoySchema, decoySchema)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := configuredPool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE`, decoySchema)); err != nil {
			t.Errorf("drop decoy schema: %v", err)
		}
	})

	cfg, err := pgxpool.ParseConfig(testDSN)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = decoySchema
	decoyPool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(decoyPool.Close)
	if _, err := decoyPool.Exec(ctx, `
		CREATE TABLE game_catalog (
			tenant_id text, game_id text, status text,
			display_enabled boolean, accepting_bets boolean
		);
		INSERT INTO game_catalog VALUES ('t1', 'dice.sicbo', 'ACTIVE', true, false)`); err != nil {
		t.Fatal(err)
	}

	store, err := gamecatalog.NewStore(decoyPool, gamecatalog.Config{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CheckAccepting(ctx, store, "t1", "dice.sicbo"); err != nil {
		t.Fatalf("configured schema acceptance = %v, want nil despite closed decoy search_path row", err)
	}
}

func TestSicboMigrationNormalizesLegacyCatalogID(t *testing.T) {
	store, pool, _ := newCatalog(t)
	ctx := context.Background()
	// Simulate a database that received the original dice-sicbo seed before
	// the canonical plugin identifier was adopted.
	if _, err := pool.Exec(ctx, `UPDATE game_catalog SET game_id='dice-sicbo' WHERE game_id='dice.sicbo'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		CREATE TABLE game_tables (game_id text NOT NULL);
		INSERT INTO game_tables VALUES ('dice-sicbo')`); err != nil {
		t.Fatal(err)
	}
	migration, err := os.ReadFile("../../db/game/migrations/012_normalize_sicbo_game_id.sql")
	if err != nil {
		t.Fatalf("read sicbo compatibility migration: %v", err)
	}
	for range 2 {
		if _, err := pool.Exec(ctx, string(migration)); err != nil {
			t.Fatalf("apply sicbo compatibility migration: %v", err)
		}
	}
	if _, err := store.Get(ctx, "t1", "dice.sicbo"); err != nil {
		t.Fatalf("canonical sicbo lookup after migration: %v", err)
	}
	if _, err := store.Get(ctx, "t1", "dice-sicbo"); !errors.Is(err, gamecatalog.ErrNotFound) {
		t.Fatalf("legacy sicbo lookup after migration = %v, want ErrNotFound", err)
	}
	var tableGameID string
	if err := pool.QueryRow(ctx, `SELECT game_id FROM game_tables`).Scan(&tableGameID); err != nil {
		t.Fatal(err)
	}
	if tableGameID != "dice.sicbo" {
		t.Fatalf("legacy sicbo table game_id after migration = %q, want dice.sicbo", tableGameID)
	}
}

func TestVisibleSearchAndPagination(t *testing.T) {
	store, _, _ := newCatalog(t)
	ctx := context.Background()
	items, err := store.ListVisible(ctx, "t1", gamecatalog.Filter{Search: "百家", Limit: 2})
	if err != nil || len(items.Items) != 2 {
		t.Fatalf("search = %+v, %v", items, err)
	}
	page, err := store.ListVisible(ctx, "t1", gamecatalog.Filter{Limit: 3})
	if err != nil || len(page.Items) != 3 || page.NextCursor == "" || !page.HasMore {
		t.Fatalf("first page = %+v, %v", page, err)
	}
	next, err := store.ListVisible(ctx, "t1", gamecatalog.Filter{Limit: 3, Cursor: page.NextCursor})
	if err != nil || len(next.Items) != 3 || next.Items[0].GameID != "dragon-tiger" {
		t.Fatalf("next page = %+v, %v", next, err)
	}
}
