package responsible

import (
	"context"
	"testing"
)

func TestSchemaAppendOnlyAndView(t *testing.T) {
	pool, gamePool, _ := newTestEnv(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO rg_restrictions
		(id,tenant_id,user_id,kind,ends_at,source,created_by) VALUES ('r1','t1','u1',2,NULL,1,'u1')`); err != nil {
		t.Fatalf("insert restriction: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE rg_restrictions SET reason='x' WHERE id='r1'`); err == nil {
		t.Fatal("expected append-only trigger to reject update")
	}
	if _, err := gamePool.Exec(ctx, `INSERT INTO bets
		(id,tenant_id,user_id,round_id,game_id,table_id,currency,total_stake_minor,odds_snapshot,status,placed_at,settled_at,total_payout_minor)
		VALUES ('b1','t1','u1','rd1','dice.sicbo','tb1','USDT',100,'{}',4,now()-interval '1 hour',now()-interval '1 hour',40)`); err != nil {
		t.Fatalf("insert bet: %v", err)
	}
	var stake, payout int64
	if err := gamePool.QueryRow(ctx, `SELECT stake_minor,payout_minor FROM rg_wager_facts
		WHERE tenant_id='t1' AND bet_id='b1'`).Scan(&stake, &payout); err != nil {
		t.Fatalf("read view: %v", err)
	}
	if stake != 100 || payout != 40 {
		t.Fatalf("view = %d/%d, want 100/40", stake, payout)
	}
}

func TestAppendOnlyTriggersRejectMutation(t *testing.T) {
	pool, _, _ := newTestEnv(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO rg_events
		(id,tenant_id,user_id,action,actor,actor_role) VALUES (1,'t1','u1','limit_set','u1','player')`); err != nil {
		t.Fatalf("insert event: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO rg_restrictions
		(id,tenant_id,user_id,kind,ends_at,source,created_by) VALUES ('r1','t1','u1',1,now()+interval '1 day',1,'u1')`); err != nil {
		t.Fatalf("insert restriction: %v", err)
	}
	rejected := []struct {
		name string
		sql  string
	}{
		{"restriction delete", `DELETE FROM rg_restrictions`},
		{"restriction truncate", `TRUNCATE rg_restrictions`},
		{"event update", `UPDATE rg_events SET action='x' WHERE id=1`},
		{"event delete", `DELETE FROM rg_events`},
		{"event truncate", `TRUNCATE rg_events`},
	}
	for _, tc := range rejected {
		if _, err := pool.Exec(ctx, tc.sql); err == nil {
			t.Fatalf("%s: expected append-only trigger to reject statement", tc.name)
		}
	}
}

// TestWagerFactsUnionsAllGameSources pins the cross-game union: every source
// keeps its own status semantics for settled/counted.
func TestWagerFactsUnionsAllGameSources(t *testing.T) {
	_, gamePool, _ := newTestEnv(t)
	ctx := context.Background()
	stmts := []string{
		`INSERT INTO bets (id,tenant_id,user_id,round_id,game_id,table_id,currency,
			total_stake_minor,odds_snapshot,status,placed_at,settled_at,total_payout_minor)
		 VALUES ('b-open','t1','u1','rd1','dice.sicbo','tb1','USDT',100,'{}',2,now()-interval '2 hour',NULL,NULL)`,
		`INSERT INTO aviator_bets (id,tenant_id,user_id,round_id,currency,stake_minor,
			idempotency_key,status,payout_minor,created_at,settled_at)
		 VALUES ('av-settled','t1','u1','rd1','USDT',200,'k1','settled',350,now()-interval '1 hour',now()-interval '1 hour')`,
		`INSERT INTO racing_bets (id,tenant_id,user_id,round_id,currency,stake_minor,
			idempotency_key,market,selection,odds_bps,status,payout_minor,created_at,settled_at)
		 VALUES ('rc-placed','t1','u1','rd1','USDT',300,'k2','win','r1',20000,'placed',0,now()-interval '1 hour',NULL)`,
	}
	for _, stmt := range stmts {
		if _, err := gamePool.Exec(ctx, stmt); err != nil {
			t.Fatalf("insert fixture row: %v", err)
		}
	}
	rows, err := gamePool.Query(ctx, `SELECT bet_id, source, settled, counted
		FROM rg_wager_facts WHERE tenant_id='t1' ORDER BY bet_id`)
	if err != nil {
		t.Fatalf("query view: %v", err)
	}
	defer rows.Close()
	type fact struct {
		id               string
		source           string
		settled, counted bool
	}
	var got []fact
	for rows.Next() {
		var f fact
		if err := rows.Scan(&f.id, &f.source, &f.settled, &f.counted); err != nil {
			t.Fatalf("scan view: %v", err)
		}
		got = append(got, f)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate view: %v", err)
	}
	want := []fact{
		{"av-settled", "aviator", true, true},
		{"b-open", "bets", false, true},
		{"rc-placed", "racing", false, true},
	}
	if len(got) != len(want) {
		t.Fatalf("view rows = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("view row %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}
