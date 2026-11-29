package lobby

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func applyLobbyMetadataMigration(t *testing.T, pool *pgxpool.Pool, name string) {
	t.Helper()
	body, err := os.ReadFile("../../db/lobby/migrations/" + name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), string(body)); err != nil {
		t.Fatalf("apply %s: %v", name, err)
	}
}

func TestLobbyMetadataMigrationBackfillsCreatedAtAndReplays(t *testing.T) {
	ctx := context.Background()
	pool := openLobbyPool(t)
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `DROP SCHEMA IF EXISTS w11_lobby CASCADE; CREATE SCHEMA w11_lobby;`); err != nil {
		t.Fatal(err)
	}
	applyLobbyMetadataMigration(t, pool, "001_init.sql")
	if _, err := pool.Exec(ctx, `ALTER TABLE lobby_games DROP COLUMN created_at;`); err != nil {
		t.Fatal(err)
	}
	applyLobbyMetadataMigration(t, pool, "002_seed_demo.sql")
	applyLobbyMetadataMigration(t, pool, "003_game_metadata.sql")
	applyLobbyMetadataMigration(t, pool, "003_game_metadata.sql")

	var games, categories, missingTimes int
	if err := pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM lobby_games),
		       (SELECT count(*) FROM lobby_categories),
		       (SELECT count(*) FROM lobby_games WHERE created_at IS NULL)`).
		Scan(&games, &categories, &missingTimes); err != nil {
		t.Fatal(err)
	}
	if games != 10 || categories != 3 || missingTimes != 0 {
		t.Fatalf("migration counts games/categories/missing_times=%d/%d/%d", games, categories, missingTimes)
	}

	if _, err := pool.Exec(ctx, `UPDATE lobby_games SET created_at='2020-01-02T03:04:05Z' WHERE id='speed-baccarat'`); err != nil {
		t.Fatal(err)
	}
	applyLobbyMetadataMigration(t, pool, "003_game_metadata.sql")
	var createdAt time.Time
	if err := pool.QueryRow(ctx, `SELECT created_at FROM lobby_games WHERE id='speed-baccarat'`).Scan(&createdAt); err != nil {
		t.Fatal(err)
	}
	if !createdAt.Equal(time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Fatalf("replay overwrote created_at: %s", createdAt)
	}
}
