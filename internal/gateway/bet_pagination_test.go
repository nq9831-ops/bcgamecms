package gateway

import (
	"fmt"
	"net/http"
	"testing"
)

func TestBetListFiltersExactWireStatusBeforeCursorPagination(t *testing.T) {
	env := newTestEnv(t, testConfig())
	token, userID := env.registerAndLogin(t, "bet_page_user", "Str0ng!Passw0rd")
	if _, err := env.gamePool.Exec(env.ctx, `
		INSERT INTO bets (id,tenant_id,user_id,round_id,round_kind,game_id,table_id,currency,total_stake_minor,total_payout_minor,odds_snapshot,status,placed_at,settled_at)
		VALUES
		('bet-page-lost','t1',$1,'round-page',1,'game-1','table-1','CNY',100,0,'{}'::jsonb,4,now()-interval '1 minute',now()),
		('bet-page-won-new','t1',$1,'round-page',1,'game-1','table-1','CNY',100,200,'{}'::jsonb,4,now()-interval '2 minutes',now()),
		('bet-page-pending','t1',$1,'round-page',1,'game-1','table-1','CNY',100,NULL,'{}'::jsonb,2,now()-interval '3 minutes',NULL),
		('bet-page-void','t1',$1,'round-page',1,'game-1','table-1','CNY',100,NULL,'{}'::jsonb,5,now()-interval '4 minutes',NULL),
		('bet-page-won-old','t1',$1,'round-page',1,'game-1','table-1','CNY',100,300,'{}'::jsonb,4,now()-interval '5 minutes',now())`, userID); err != nil {
		t.Fatal(err)
	}

	first := env.request(t, http.MethodGet, "/v1/bets?status=won&limit=1", nil, token, nil)
	if first.Code != http.StatusOK {
		t.Fatalf("first won page status = %d body=%s", first.Code, first.Body.String())
	}
	firstItems := decodeDataList(t, first)
	if len(firstItems) != 1 || firstItems[0].(map[string]any)["id"] != "bet-page-won-new" {
		t.Fatalf("first won page = %#v, want only bet-page-won-new", firstItems)
	}
	firstMeta := decodeMeta(t, first)
	if firstMeta["has_more"] != true {
		t.Fatalf("first won page meta = %#v, want has_more=true", firstMeta)
	}
	cursor, _ := firstMeta["next_cursor"].(string)
	if cursor == "" {
		t.Fatalf("first won page has no cursor: %#v", firstMeta)
	}

	second := env.request(t, http.MethodGet, "/v1/bets?status=won&limit=1&cursor="+cursor, nil, token, nil)
	if second.Code != http.StatusOK {
		t.Fatalf("second won page status = %d body=%s", second.Code, second.Body.String())
	}
	secondItems := decodeDataList(t, second)
	if len(secondItems) != 1 || secondItems[0].(map[string]any)["id"] != "bet-page-won-old" {
		t.Fatalf("second won page = %#v, want only bet-page-won-old", secondItems)
	}
	if meta := decodeMeta(t, second); meta["has_more"] != false {
		t.Fatalf("second won page meta = %#v, want has_more=false", meta)
	}

	for _, tc := range []struct{ status, id string }{
		{"pending", "bet-page-pending"},
		{"void", "bet-page-void"},
	} {
		t.Run(tc.status, func(t *testing.T) {
			rec := env.request(t, http.MethodGet, fmt.Sprintf("/v1/bets?status=%s&limit=1", tc.status), nil, token, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s page status = %d body=%s", tc.status, rec.Code, rec.Body.String())
			}
			items := decodeDataList(t, rec)
			if len(items) != 1 || items[0].(map[string]any)["id"] != tc.id {
				t.Fatalf("%s page = %#v, want only %s", tc.status, items, tc.id)
			}
			if meta := decodeMeta(t, rec); meta["has_more"] != false {
				t.Fatalf("%s page meta = %#v, want has_more=false", tc.status, meta)
			}
		})
	}
}
