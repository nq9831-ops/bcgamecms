package game

import (
	"context"
	"testing"
)

func seedGameTable(t *testing.T, s *Store, tenantID, tableID, gameID, currency string, minStake, maxStake int64, status int16) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(), `
		INSERT INTO game_tables (id, tenant_id, game_id, currency, min_bet_minor, max_bet_minor, status, odds_config)
		VALUES ($1, $2, $3, $4, $5, $6, $7, '{}'::jsonb)`,
		tableID, tenantID, gameID, currency, minStake, maxStake, status); err != nil {
		t.Fatalf("seed game table: %v", err)
	}
}

func TestPlaceBetEnforcesTableLimits(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedGameTable(t, s, "t1", "table-1", "game-1", "CNY", 100, 5000, 1)
	seedRound(t, s, "t1", "round-1")

	if _, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "game-1", "table-1", "CNY", 99, "2.00", "main.player", "player", "too-small"); err == nil {
		t.Fatal("stake below table minimum must be rejected")
	}
	if _, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "game-1", "table-1", "CNY", 5001, "2.00", "main.player", "player", "too-large"); err == nil {
		t.Fatal("stake above table maximum must be rejected")
	}
	if _, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "game-1", "table-1", "CNY", 1000, "2.00", "main.player", "player", "valid"); err != nil {
		t.Fatalf("stake within limits: %v", err)
	}
	wantBalance(t, lg, walletID, 9000, 1000)
}

func TestPlaceBetRejectsInactiveOrMismatchedTable(t *testing.T) {
	tests := []struct {
		name        string
		tableStatus int16
		gameID      string
		currency    string
	}{
		{name: "inactive table", tableStatus: 2, gameID: "game-1", currency: "CNY"},
		{name: "game mismatch", tableStatus: 1, gameID: "other-game", currency: "CNY"},
		{name: "currency mismatch", tableStatus: 1, gameID: "game-1", currency: "USD"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, lg := setupGame(t)
			seedWallet(t, lg, "t1", "u1", "CNY", 10000)
			seedGameTable(t, s, "t1", "table-1", "game-1", "CNY", 100, 5000, tt.tableStatus)
			seedRound(t, s, "t1", "round-1")
			if _, err := s.PlaceBet(context.Background(), lg, "t1", "u1", "round-1", tt.gameID, "table-1", tt.currency, 1000, "2.00", "main.player", "player", "key"); err == nil {
				t.Fatal("invalid table configuration must be rejected")
			}
		})
	}
}
