package game

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"
	"time"
)

func TestListBetsFiltersAndCursorPagination(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	seedWallet(t, lg, "t1", "u1", "CNY", 100000)
	seedGameTable(t, s, "t1", "table-1", "game-1", "CNY", 100, 5000, 1)
	seedRound(t, s, "t1", "round-1")

	ids := []string{
		mustPlaceBet(t, s, lg, "query-1"),
		mustPlaceBet(t, s, lg, "query-2"),
		mustPlaceBet(t, s, lg, "query-3"),
	}
	base := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	for i, id := range ids {
		if _, err := s.pool.Exec(ctx, `UPDATE bets SET placed_at = $2 WHERE id = $1`, id, base.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatalf("set placed_at: %v", err)
		}
	}

	page, err := s.ListBets(ctx, "t1", BetFilter{RoundID: "round-1", UserID: "u1", Status: BetStatusAccepted, Limit: 2})
	if err != nil {
		t.Fatalf("list first page: %v", err)
	}
	if len(page.Bets) != 2 || page.NextCursor == "" {
		t.Fatalf("first page = %d bets, cursor %q; want 2 and cursor", len(page.Bets), page.NextCursor)
	}
	if page.Bets[0].ID != ids[2] || page.Bets[1].ID != ids[1] {
		t.Fatalf("first page ids = %s, %s; want %s, %s", page.Bets[0].ID, page.Bets[1].ID, ids[2], ids[1])
	}

	page, err = s.ListBets(ctx, "t1", BetFilter{RoundID: "round-1", UserID: "u1", Status: BetStatusAccepted, Limit: 2, Cursor: page.NextCursor})
	if err != nil {
		t.Fatalf("list second page: %v", err)
	}
	if len(page.Bets) != 1 || page.Bets[0].ID != ids[0] || page.NextCursor != "" {
		t.Fatalf("second page = %+v, want only %s and no cursor", page, ids[0])
	}

	page, err = s.ListBets(ctx, "t1", BetFilter{From: base.Add(time.Minute), To: base.Add(2 * time.Minute), Limit: 10})
	if err != nil {
		t.Fatalf("list time range: %v", err)
	}
	if len(page.Bets) != 2 {
		t.Fatalf("time range bets = %d, want 2", len(page.Bets))
	}

	page, err = s.ListBets(ctx, "other-tenant", BetFilter{RoundID: "round-1", Limit: 10})
	if err != nil {
		t.Fatalf("list other tenant: %v", err)
	}
	if len(page.Bets) != 0 {
		t.Fatalf("other tenant bets = %d, want 0", len(page.Bets))
	}
}

func TestGetBetIncludesItems(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedGameTable(t, s, "t1", "table-1", "game-1", "CNY", 100, 5000, 1)
	seedRound(t, s, "t1", "round-1")
	betID := mustPlaceBet(t, s, lg, "get-bet")

	detail, err := s.GetBet(ctx, "t1", betID)
	if err != nil {
		t.Fatalf("get bet: %v", err)
	}
	if detail.Bet.ID != betID || detail.Bet.RoundID != "round-1" || detail.Bet.UserID != "u1" {
		t.Fatalf("bet detail = %+v, want original identities", detail.Bet)
	}
	if len(detail.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(detail.Items))
	}
	item := detail.Items[0]
	if item.BetType != "main.player" || item.Selection != "player" || item.StakeMinor != 1000 || item.OddsSnapshot != "2.00" {
		t.Fatalf("item = %+v, want placed item snapshot", item)
	}

	if _, err := s.GetBet(ctx, "other-tenant", betID); err == nil {
		t.Fatal("GetBet must enforce tenant isolation")
	}
}

func TestListBetsRejectsInvalidCursor(t *testing.T) {
	s, _ := setupGame(t)
	_, err := s.ListBets(context.Background(), "t1", BetFilter{Cursor: "not-a-cursor"})
	if !errors.Is(err, ErrInvalidBetCursor) {
		t.Fatalf("invalid cursor error = %v, want ErrInvalidBetCursor", err)
	}
	if err.Error() != "game: invalid bet cursor" {
		t.Fatalf("invalid cursor error = %q, want game: invalid bet cursor", err)
	}
}

func TestDecodeBetCursorWrapsInvalidCursorSentinel(t *testing.T) {
	encode := func(raw string) string {
		return base64.RawURLEncoding.EncodeToString([]byte(raw))
	}
	for _, cursor := range []string{
		"not-a-cursor",
		encode("missing-separator"),
		encode("missing-id|"),
		encode("not-a-time|bet-1"),
	} {
		t.Run(cursor, func(t *testing.T) {
			_, _, err := decodeBetCursor(cursor)
			if !errors.Is(err, ErrInvalidBetCursor) {
				t.Fatalf("decodeBetCursor(%q) error = %v, want ErrInvalidBetCursor", cursor, err)
			}
			if err.Error() != "game: invalid bet cursor" {
				t.Fatalf("decodeBetCursor(%q) error = %q, want game: invalid bet cursor", cursor, err)
			}
		})
	}
}
