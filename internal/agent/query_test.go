package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func setupW13Game(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := mustPool(t, "", "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=w13_game,agent")
	t.Cleanup(pool.Close)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `DROP SCHEMA IF EXISTS w13_game CASCADE; CREATE SCHEMA w13_game;`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		CREATE TABLE w13_game.bets (
			id text PRIMARY KEY, tenant_id text NOT NULL, user_id text NOT NULL,
			status smallint NOT NULL, currency text NOT NULL,
			total_stake_minor bigint NOT NULL, total_payout_minor bigint,
			settled_at timestamptz
		)`); err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestListDownlinesReturnsThreeLevelsAndScopesTenant(t *testing.T) {
	pool, _, _ := setupAgent(t)
	ctx := context.Background()
	insertAgent(t, pool, "t1", "a1", "", 1)
	insertAgent(t, pool, "t2", "a1", "", 1)
	insertAgent(t, pool, "t2", "frgn", "a1", 1)
	for _, edge := range [][2]string{{"a1", "a2"}, {"a2", "a3"}, {"a3", "a4"}} {
		if err := NewStore(pool, "t1", nil).Bind(ctx, edge[0], edge[1]); err != nil {
			t.Fatal(err)
		}
	}
	got, err := NewStore(pool, "t1", nil).ListDownlines(ctx, "a1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("downlines=%+v", got)
	}
	for i, want := range []struct {
		user, parent string
		depth        int
	}{{"a2", "a1", 1}, {"a3", "a2", 2}, {"a4", "a3", 3}} {
		if got[i].UserID != want.user || got[i].ParentUserID != want.parent || got[i].Depth != want.depth || got[i].BoundAt.IsZero() {
			t.Fatalf("downline %d=%+v want %+v", i, got[i], want)
		}
	}
	if _, err := NewStore(pool, "t1", nil).ListDownlines(ctx, "not-agent"); !errors.Is(err, ErrNotAgent) {
		t.Fatalf("non-agent err=%v want ErrNotAgent", err)
	}
}

func TestAgentSummaryAndCommissionRecords(t *testing.T) {
	pool, _, _ := setupAgent(t)
	ctx := context.Background()
	insertAgent(t, pool, "t1", "a1", "", 1)
	insertAgent(t, pool, "t2", "a1", "", 1)
	setAgentBasis(t, pool, "t1", "a1", BasisTurnover)
	insertPlan(t, pool, "t1", 1, BasisTurnover, 1000, "2026-10-01T00:00:00Z")
	s := NewStore(pool, "t1", staticSource{totals: PeriodTotals{TurnoverMinor: 1000, Currency: "CNY"}})
	first, err := s.ComputeCommission(ctx, "a1", "2026-10")
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.ComputeCommission(ctx, "a1", "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE commission_records SET created_at='2026-10-15T00:00:00Z' WHERE id=$1`, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE commission_records SET created_at='2026-11-15T00:00:00Z' WHERE id=$1`, second.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO commission_records
			(id,tenant_id,agent_id,period,currency,basis,base_minor,rate_bp,amount_minor,status)
		VALUES ('foreign-record','t2','a1','2026-11','CNY',1,99999,10000,99999,1)`); err != nil {
		t.Fatal(err)
	}
	summary, err := s.AgentSummary(ctx, "a1", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	if summary.AgentCode == "" || summary.Level != 1 || summary.DownlineCount != 0 || summary.Currency != "CNY" ||
		summary.TurnoverMinor != 2000 || summary.CommissionMinor != first.AmountMinor+second.AmountMinor {
		t.Fatalf("summary=%+v", summary)
	}
	usd, err := s.AgentSummary(ctx, "a1", "USD")
	if err != nil || usd.TurnoverMinor != 0 || usd.CommissionMinor != 0 {
		t.Fatalf("usd=%+v err=%v", usd, err)
	}
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 1, 0)
	records, err := s.ListCommissionRecords(ctx, "a1", from, to)
	if err != nil || len(records) != 1 || records[0].ID != second.ID {
		t.Fatalf("records=%+v err=%v", records, err)
	}
	all, err := s.ListCommissionRecords(ctx, "a1", from.AddDate(0, -1, 0), to)
	if err != nil || len(all) != 2 {
		t.Fatalf("all=%+v err=%v", all, err)
	}
	if _, err := s.AgentSummary(ctx, "not-agent", "CNY"); !errors.Is(err, ErrNotAgent) {
		t.Fatalf("summary non-agent err=%v", err)
	}
	if _, err := s.ListCommissionRecords(ctx, "not-agent", from, to); !errors.Is(err, ErrNotAgent) {
		t.Fatalf("records non-agent err=%v", err)
	}
}

func TestBetSourceAggregatesSettledDownlineBets(t *testing.T) {
	pool, _, _ := setupAgent(t)
	ctx := context.Background()
	insertAgent(t, pool, "t1", "a1", "", 1)
	insertAgent(t, pool, "t2", "a1", "", 1)
	for _, edge := range [][2]string{{"a1", "a2"}, {"a2", "a3"}, {"a3", "a4"}, {"a4", "a5"}} {
		if err := NewStore(pool, "t1", nil).Bind(ctx, edge[0], edge[1]); err != nil {
			t.Fatal(err)
		}
	}
	insertAgent(t, pool, "t1", "a6", "a5", 1)
	insertAgent(t, pool, "t1", "a7", "a6", 1)
	game := setupW13Game(t)
	source := NewBetSource(game)
	seedBet := func(tenant, user string, status int16, settledAt time.Time, stake, payout int64) {
		t.Helper()
		if _, err := game.Exec(ctx, `
			INSERT INTO bets (id,tenant_id,user_id,status,currency,total_stake_minor,total_payout_minor,settled_at)
			VALUES (gen_random_uuid()::text,$1,$2,$3,'CNY',$4,$5,$6)`,
			tenant, user, status, stake, payout, settledAt); err != nil {
			t.Fatal(err)
		}
	}
	november := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	seedBet("t1", "a2", 4, november, 1000, 400)
	seedBet("t1", "a3", 4, november, 2000, 2500)
	seedBet("t1", "a4", 4, november, 3000, 1000)
	seedBet("t1", "a5", 4, november, 4000, 5000)
	seedBet("t1", "a1", 4, november, 99999, 0)
	seedBet("t1", "a7", 4, november, 99999, 0)
	seedBet("t1", "outside", 4, november, 99999, 0)
	seedBet("t2", "a2", 4, november, 99999, 0)
	seedBet("t1", "a2", 3, november, 99999, 0)
	seedBet("t1", "a2", 4, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), 99999, 0)

	totals, err := source.Aggregate(ctx, "t1", "a1", "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	if totals.TurnoverMinor != 10000 || totals.NGRMinor != 1100 || totals.Currency != "CNY" {
		t.Fatalf("totals=%+v want 10000/1100/CNY", totals)
	}
	empty, err := source.Aggregate(ctx, "t1", "a1", "2025-01")
	if err != nil || empty != (PeriodTotals{}) {
		t.Fatalf("empty=%+v err=%v", empty, err)
	}
	for _, period := range []string{"2026-13", "2026-1", "not-a-month"} {
		if _, err := source.Aggregate(ctx, "t1", "a1", period); err == nil {
			t.Fatalf("period %q should fail", period)
		}
	}

	setAgentBasis(t, pool, "t1", "a1", BasisTurnover)
	insertPlan(t, pool, "t1", 1, BasisTurnover, 1000, "2026-11-01T00:00:00Z")
	record, err := NewStore(pool, "t1", source).ComputeCommission(ctx, "a1", "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	if record.BaseMinor != 10000 || record.AmountMinor != 1000 {
		t.Fatalf("record=%+v", record)
	}
}
