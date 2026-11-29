package agent

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestMonthlyAgentQueriesAggregateSettledBetsAndPeriodCommissions(t *testing.T) {
	pool, _, _ := setupAgent(t)
	ctx := context.Background()
	for _, agent := range [][2]string{{"a1", ""}, {"a2", "a1"}, {"a3", "a2"}, {"a4", "a3"}, {"a5", "a4"}, {"a6", "a5"}, {"a7", "a6"}} {
		insertAgent(t, pool, "t1", agent[0], agent[1], 1)
	}
	insertAgent(t, pool, "t2", "a1", "", 1)
	insertAgent(t, pool, "t2", "a2", "a1", 1)
	game := setupW13Game(t)
	s := NewStoreWithBets(pool, game, "t1", nil)
	seedBet := func(tenant, user, currency string, status int16, settledAt time.Time, stake int64) {
		t.Helper()
		if _, err := game.Exec(ctx, `
			INSERT INTO bets (id,tenant_id,user_id,status,currency,total_stake_minor,total_payout_minor,settled_at)
			VALUES (gen_random_uuid()::text,$1,$2,$3,$4,$5,0,$6)`,
			tenant, user, status, currency, stake, settledAt); err != nil {
			t.Fatal(err)
		}
	}
	novemberStart := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	novemberEnd := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	seedBet("t1", "a2", "CNY", 4, novemberStart, 1000)
	seedBet("t1", "a3", "CNY", 4, novemberEnd.Add(-time.Nanosecond), 2000)
	seedBet("t1", "a1", "CNY", 4, novemberStart, 99999)
	seedBet("t1", "a7", "CNY", 4, novemberStart, 99999)
	seedBet("t1", "a2", "USD", 4, novemberStart, 88888)
	seedBet("t1", "a2", "CNY", 3, novemberStart, 99999)
	seedBet("t1", "a2", "CNY", 4, novemberEnd, 99999)
	seedBet("t1", "a2", "CNY", 4, novemberStart.Add(-time.Nanosecond), 99999)
	seedBet("t2", "a2", "CNY", 4, novemberStart, 99999)
	seedBet("t1", "outsider", "CNY", 4, novemberStart, 99999)

	if _, err := pool.Exec(ctx, `
		INSERT INTO commission_records
			(id,tenant_id,agent_id,period,currency,basis,base_minor,rate_bp,amount_minor,status,created_at)
		VALUES
			('direct-nov','t1','a2','2026-11','CNY',1,1000,200,20,2,'2026-12-15T00:00:00Z'),
			('indirect-nov','t1','a3','2026-11','CNY',1,2000,150,30,1,'2026-10-15T00:00:00Z'),
			('root-oct','t1','a1','2026-10','CNY',1,5000,100,50,2,'2026-11-15T00:00:00Z'),
			('root-nov','t1','a1','2026-11','CNY',1,3000,133,40,2,'2026-12-15T00:00:00Z'),
			('direct-dec','t1','a2','2026-12','CNY',1,9000,1000,900,2,'2026-11-15T00:00:00Z'),
			('direct-usd','t1','a2','2026-11','USD',1,8000,1000,800,2,'2026-11-15T00:00:00Z'),
			('foreign-nov','t2','a2','2026-11','CNY',1,9000,1000,900,2,'2026-11-15T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}

	summary, err := s.AgentSummaryForMonth(ctx, "a1", "CNY", "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	if summary.MonthBetMinor != 3000 || summary.MonthCommissionMinor != 40 || summary.Currency != "CNY" {
		t.Fatalf("monthly summary=%+v want bet=3000 commission=40", summary)
	}
	if summary.TurnoverMinor != 8000 || summary.CommissionMinor != 90 || summary.DownlineCount != 5 {
		t.Fatalf("cumulative summary=%+v want turnover=8000 commission=90 downlines=5", summary)
	}

	downlines, err := s.ListDownlinesForMonth(ctx, "a1", "CNY", "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	if len(downlines) != 5 {
		t.Fatalf("downlines=%+v want five", downlines)
	}
	want := map[string][2]int64{"a2": {1000, 20}, "a3": {2000, 30}}
	for _, downline := range downlines {
		if downline.MonthBetMinor != want[downline.UserID][0] || downline.MonthCommissionMinor != want[downline.UserID][1] {
			t.Errorf("downline=%+v want monthly=%v", downline, want[downline.UserID])
		}
	}

	records, err := s.ListCommissionRecordsForMonth(ctx, "a1", "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].ID != "root-nov" {
		t.Fatalf("period records=%+v want only root-nov regardless of created_at", records)
	}
	records, err = s.ListCommissionRecordsForMonth(ctx, "a2", "2026-11")
	if err != nil || len(records) != 2 {
		t.Fatalf("agent period records=%+v err=%v want CNY and USD", records, err)
	}

	empty, err := s.AgentSummaryForMonth(ctx, "a1", "CNY", "2026-09")
	if err != nil || empty.MonthBetMinor != 0 || empty.MonthCommissionMinor != 0 {
		t.Fatalf("empty summary=%+v err=%v", empty, err)
	}
	emptyDownlines, err := s.ListDownlinesForMonth(ctx, "a1", "CNY", "2026-09")
	if err != nil {
		t.Fatal(err)
	}
	for _, downline := range emptyDownlines {
		if downline.MonthBetMinor != 0 || downline.MonthCommissionMinor != 0 {
			t.Fatalf("empty downline=%+v", downline)
		}
	}
	emptyRecords, err := s.ListCommissionRecordsForMonth(ctx, "a1", "2026-09")
	if err != nil || len(emptyRecords) != 0 {
		t.Fatalf("empty records=%+v err=%v", emptyRecords, err)
	}
}

func TestMonthlyBetQueriesRequireExplicitBetsPool(t *testing.T) {
	pool, _, _ := setupAgent(t)
	insertAgent(t, pool, "t1", "a1", "", 1)
	insertAgent(t, pool, "t1", "a2", "a1", 1)
	for _, store := range []*Store{NewStore(pool, "t1", nil), NewStoreWithBets(pool, nil, "t1", nil)} {
		if _, err := store.AgentSummaryForMonth(context.Background(), "a1", "CNY", "2026-11"); !errors.Is(err, ErrBetsPoolRequired) {
			t.Errorf("summary err=%v want ErrBetsPoolRequired", err)
		}
		if _, err := store.ListDownlinesForMonth(context.Background(), "a1", "CNY", "2026-11"); !errors.Is(err, ErrBetsPoolRequired) {
			t.Errorf("downlines err=%v want ErrBetsPoolRequired", err)
		}
	}
	if _, err := NewStore(pool, "t1", nil).ListCommissionRecordsForMonth(context.Background(), "a1", "2026-11"); err != nil {
		t.Fatalf("commission-only query should not require bets pool: %v", err)
	}
}

func TestMonthlyAgentQueriesValidatePeriodAndOwner(t *testing.T) {
	pool, _, _ := setupAgent(t)
	game := setupW13Game(t)
	s := NewStoreWithBets(pool, game, "t1", nil)
	insertAgent(t, pool, "t1", "a1", "", 1)
	for _, period := range []string{"", "2026-1", "2026-13", "2026-11-01", "not-a-month"} {
		if _, err := s.AgentSummaryForMonth(context.Background(), "a1", "CNY", period); err == nil {
			t.Errorf("summary period %q should fail", period)
		}
		if _, err := s.ListDownlinesForMonth(context.Background(), "a1", "CNY", period); err == nil {
			t.Errorf("downlines period %q should fail", period)
		}
		if _, err := s.ListCommissionRecordsForMonth(context.Background(), "a1", period); err == nil {
			t.Errorf("records period %q should fail", period)
		}
	}
	if _, err := s.AgentSummaryForMonth(context.Background(), "missing", "CNY", "2026-11"); !errors.Is(err, ErrNotAgent) {
		t.Fatalf("summary missing owner err=%v", err)
	}
	if _, err := s.ListDownlinesForMonth(context.Background(), "missing", "CNY", "2026-11"); !errors.Is(err, ErrNotAgent) {
		t.Fatalf("downlines missing owner err=%v", err)
	}
	if _, err := s.ListCommissionRecordsForMonth(context.Background(), "missing", "2026-11"); !errors.Is(err, ErrNotAgent) {
		t.Fatalf("records missing owner err=%v", err)
	}
}
