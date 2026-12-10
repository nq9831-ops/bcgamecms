package betops

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	pool, schema := newTestEnv(t)
	s, err := NewStore(pool, Config{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func seedBet(t *testing.T, s *Store, id, round, user, game, device string, amount int64, status int16, placed time.Time) {
	t.Helper()
	ctx := context.Background()
	_, err := s.pool.Exec(ctx, `INSERT INTO bets
		(id,tenant_id,user_id,round_id,game_id,table_id,currency,total_stake_minor,odds_snapshot,status,source,device_id)
		VALUES ($1,'t1',$2,$3,$4,'tb1','CNY',$5,'{}',$6,1,$7)`,
		id, user, round, game, amount, status, nullable(device))
	if err != nil {
		t.Fatalf("seed bet %s: %v", id, err)
	}
}

func nullable(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func TestQueryRequiresIndexedPredicateAndTimeWindow(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	base := BetFilter{From: now.Add(-24 * time.Hour), To: now}

	if _, err := s.QueryBets(ctx, "t1", BetFilter{From: base.From, To: base.To}); err == nil {
		t.Fatal("expected no-index rejection")
	} else if v, ok := err.(*Violation); !ok || v.Code != "BOB_QUERY_NO_INDEX" {
		t.Fatalf("want BOB_QUERY_NO_INDEX, got %v", err)
	}
	if _, err := s.QueryBets(ctx, "t1", BetFilter{UserID: "u1"}); err == nil {
		t.Fatal("expected missing time window rejection")
	} else if v, ok := err.(*Violation); !ok || v.Code != "BOB_QUERY_TIME_REQUIRED" {
		t.Fatalf("want BOB_QUERY_TIME_REQUIRED, got %v", err)
	}
	if _, err := s.QueryBets(ctx, "t1", BetFilter{UserID: "u1", From: now.Add(-60 * 24 * time.Hour), To: now}); err == nil {
		t.Fatal("expected range-too-wide rejection")
	} else if v, ok := err.(*Violation); !ok || v.Code != "BOB_QUERY_RANGE_TOO_WIDE" {
		t.Fatalf("want BOB_QUERY_RANGE_TOO_WIDE, got %v", err)
	}
}

func TestQueryBetsCursorPaging(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for i := 0; i < 5; i++ {
		seedBet(t, s, "b"+string(rune('1'+i)), "r1", "u1", "dice", "", 100, 2, now.Add(-time.Duration(i)*time.Hour))
	}
	f := BetFilter{RoundID: "r1", From: now.Add(-24 * time.Hour), To: now.Add(time.Hour), Limit: 2}
	page1, err := s.QueryBets(ctx, "t1", f)
	if err != nil {
		t.Fatal(err)
	}
	if len(page1.Bets) != 2 || !page1.HasMore || page1.NextCursor == "" {
		t.Fatalf("page1 len=%d hasMore=%v cursor=%q", len(page1.Bets), page1.HasMore, page1.NextCursor)
	}
	// descending by placed_at
	if page1.Bets[0].PlacedAt.Before(page1.Bets[1].PlacedAt) {
		t.Fatal("expected descending placed_at")
	}
	f.Cursor = page1.NextCursor
	page2, err := s.QueryBets(ctx, "t1", f)
	if err != nil {
		t.Fatal(err)
	}
	if len(page2.Bets) != 2 {
		t.Fatalf("page2 len=%d want 2", len(page2.Bets))
	}
	for _, a := range page1.Bets {
		for _, b := range page2.Bets {
			if a.ID == b.ID {
				t.Fatalf("overlapping bet %s across pages", a.ID)
			}
		}
	}
}

func TestGetSnapshotMissingFields(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	seedBet(t, s, "bs1", "r1", "u1", "dice", "", 100, 2, time.Now().UTC())
	snap, err := s.GetSnapshot(ctx, "t1", "bs1")
	if err != nil {
		t.Fatal(err)
	}
	if snap.Bet.ID != "bs1" || len(snap.Items) != 0 {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	missing := map[string]bool{}
	for _, m := range snap.Missing {
		missing[m] = true
	}
	if !missing["rule_version"] || !missing["device_id"] || !missing["client_ip"] {
		t.Fatalf("want missing optional fields, got %v", snap.Missing)
	}
	if _, err := s.GetSnapshot(ctx, "t1", "nope"); err == nil {
		t.Fatal("expected not found")
	}
}

func TestSearchHistoryCriteriaOnly(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	criteria := map[string]any{"round_id": "r1", "from": "2026-01-01", "to": "2026-01-02"}
	if err := s.RecordSearch(ctx, "t1", "ops1", criteria, 3); err != nil {
		t.Fatal(err)
	}
	recs, err := s.ListSearchHistory(ctx, "t1", "ops1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].ResultCount != 3 {
		t.Fatalf("unexpected history: %+v", recs)
	}
	var decoded map[string]any
	if err := json.Unmarshal(recs[0].Criteria, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["round_id"] != "r1" {
		t.Fatalf("criteria not stored: %s", recs[0].Criteria)
	}
}
