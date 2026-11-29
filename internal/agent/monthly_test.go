package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func seedMonthlyCommission(t *testing.T, pool *pgxpool.Pool, id, tenantID, agentID, period, currency string, base, amount int64, status int16) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO commission_records
			(id,tenant_id,agent_id,period,currency,basis,base_minor,rate_bp,amount_minor,status,created_at)
		VALUES ($1,$2,$3,$4,$5,1,$6,1000,$7,$8,'2025-01-15T00:00:00Z')`,
		id, tenantID, agentID, period, currency, base, amount, status); err != nil {
		t.Fatal(err)
	}
}

func TestAgentMonthlyQueriesAggregateSettledBetsAndPeriodCommissions(t *testing.T) {
	pool, _, _ := setupAgent(t)
	bets := setupW13Game(t)
	ctx := context.Background()
	insertAgent(t, pool, "t1", "a1", "", 1)
	insertAgent(t, pool, "t2", "a1", "", 1)
	for _, edge := range [][2]string{{"a1", "a2"}, {"a2", "a3"}} {
		if err := NewStore(pool, "t1", nil).Bind(ctx, edge[0], edge[1]); err != nil {
			t.Fatal(err)
		}
	}
	insertAgent(t, pool, "t1", "out", "", 1)
	seedBet := func(id, tenantID, userID, currency string, status int16, settledAt time.Time, stake int64) {
		t.Helper()
		if _, err := bets.Exec(ctx, `
			INSERT INTO bets (id,tenant_id,user_id,status,currency,total_stake_minor,total_payout_minor,settled_at)
			VALUES ($1,$2,$3,$4,$5,$6,0,$7)`, id, tenantID, userID, status, currency, stake, settledAt); err != nil {
			t.Fatal(err)
		}
	}
	seedBet("nov-start", "t1", "a2", "CNY", 4, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), 1000)
	seedBet("nov-offset", "t1", "a2", "CNY", 4, time.Date(2026, 10, 31, 19, 0, 0, 0, time.FixedZone("EST", -5*60*60)), 2000)
	seedBet("nov-end", "t1", "a3", "CNY", 4, time.Date(2026, 11, 30, 23, 59, 59, 999999999, time.UTC), 3000)
	seedBet("dec-start", "t1", "a3", "CNY", 4, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), 4000)
	seedBet("outside-local", "t1", "a2", "CNY", 4, time.Date(2026, 11, 1, 7, 59, 59, 0, time.FixedZone("CST", 8*60*60)), 8000)
	seedBet("unsettled", "t1", "a2", "CNY", 3, time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC), 16000)
	seedBet("root-bet", "t1", "a1", "CNY", 4, time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC), 32000)
	seedBet("outside-bet", "t1", "out", "CNY", 4, time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC), 64000)
	seedBet("foreign-bet", "t2", "a2", "CNY", 4, time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC), 128000)
	seedBet("usd-bet", "t1", "a2", "USD", 4, time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC), 256000)

	seedMonthlyCommission(t, pool, "oct", "t1", "a1", "2026-10", "CNY", 1000, 50, StatusSettled)
	seedMonthlyCommission(t, pool, "nov", "t1", "a1", "2026-11", "CNY", 6000, 250, StatusSettled)
	seedMonthlyCommission(t, pool, "dec", "t1", "a1", "2026-12", "CNY", 4000, 300, StatusPending)
	seedMonthlyCommission(t, pool, "usd", "t1", "a1", "2026-11", "USD", 9000, 900, StatusSettled)
	seedMonthlyCommission(t, pool, "foreign", "t2", "a1", "2026-11", "CNY", 9000, 900, StatusSettled)
	seedMonthlyCommission(t, pool, "downline", "t1", "a2", "2026-11", "CNY", 3000, 125, StatusPending)

	s := NewStoreWithBets(pool, bets, "t1", nil)
	summary, err := s.AgentSummaryForMonth(ctx, "a1", "CNY", "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	if summary.AgentCode == "" || summary.Level != 1 || summary.DownlineCount != 2 || summary.Currency != "CNY" {
		t.Fatalf("summary hierarchy=%+v", summary)
	}
	if summary.MonthBetMinor != 6000 || summary.MonthCommissionMinor != 250 {
		t.Fatalf("summary monthly=%+v want bet=6000 commission=250", summary)
	}
	if summary.TurnoverMinor != 11000 || summary.CommissionMinor != 600 {
		t.Fatalf("summary lifetime=%+v want turnover=11000 commission=600", summary)
	}

	downlines, err := s.ListDownlinesForMonth(ctx, "a1", "CNY", "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	if len(downlines) != 2 || downlines[0].UserID != "a2" || downlines[1].UserID != "a3" {
		t.Fatalf("downlines=%+v", downlines)
	}
	if downlines[0].MonthBetMinor != 3000 || downlines[0].MonthCommissionMinor != 125 ||
		downlines[1].MonthBetMinor != 3000 || downlines[1].MonthCommissionMinor != 0 {
		t.Fatalf("downline monthly=%+v", downlines)
	}
	for _, downline := range downlines {
		if downline.BoundAt.Location() != time.UTC {
			t.Fatalf("bound_at=%s want UTC", downline.BoundAt)
		}
	}

	records, err := s.ListCommissionRecordsForMonth(ctx, "a1", "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 || records[0].Currency != "USD" || records[0].ID != "usd" ||
		records[1].Currency != "CNY" || records[1].ID != "nov" {
		t.Fatalf("monthly records=%+v want USD then CNY snapshots", records)
	}

	empty, err := s.AgentSummaryForMonth(ctx, "a1", "CNY", "2025-01")
	if err != nil {
		t.Fatal(err)
	}
	if empty.MonthBetMinor != 0 || empty.MonthCommissionMinor != 0 ||
		empty.TurnoverMinor != summary.TurnoverMinor || empty.CommissionMinor != summary.CommissionMinor {
		t.Fatalf("empty month=%+v want zero monthly and unchanged lifetime", empty)
	}
	emptyDownlines, err := s.ListDownlinesForMonth(ctx, "a1", "CNY", "2025-01")
	if err != nil || len(emptyDownlines) != 2 {
		t.Fatalf("empty downlines=%+v err=%v", emptyDownlines, err)
	}
	for _, downline := range emptyDownlines {
		if downline.MonthBetMinor != 0 || downline.MonthCommissionMinor != 0 {
			t.Fatalf("empty downline=%+v", downline)
		}
	}
	emptyRecords, err := s.ListCommissionRecordsForMonth(ctx, "a1", "2025-01")
	if err != nil || emptyRecords == nil || len(emptyRecords) != 0 {
		t.Fatalf("empty records=%#v err=%v want non-nil empty slice", emptyRecords, err)
	}
}

func TestAgentMonthlyQueriesValidatePeriodOwnerAndBetsPool(t *testing.T) {
	pool, _, _ := setupAgent(t)
	ctx := context.Background()
	insertAgent(t, pool, "t1", "a1", "", 1)
	withoutBets := NewStore(pool, "t1", nil)
	if _, err := withoutBets.AgentSummaryForMonth(ctx, "a1", "CNY", "2026-11"); !errors.Is(err, ErrBetsPoolRequired) {
		t.Fatalf("summary without bets err=%v want ErrBetsPoolRequired", err)
	}
	if _, err := withoutBets.ListDownlinesForMonth(ctx, "a1", "CNY", "2026-11"); !errors.Is(err, ErrBetsPoolRequired) {
		t.Fatalf("downlines without bets err=%v want ErrBetsPoolRequired", err)
	}

	bets := setupW13Game(t)
	s := NewStoreWithBets(pool, bets, "t1", nil)
	for _, period := range []string{"", "2026-1", "2026-13", "2026-00", "not-a-month", "2026-W47", "0000-01"} {
		if _, err := s.AgentSummaryForMonth(ctx, "a1", "CNY", period); err == nil {
			t.Errorf("summary accepted invalid period %q", period)
		}
		if _, err := s.ListDownlinesForMonth(ctx, "a1", "CNY", period); err == nil {
			t.Errorf("downlines accepted invalid period %q", period)
		}
		if _, err := s.ListCommissionRecordsForMonth(ctx, "a1", period); err == nil {
			t.Errorf("records accepted invalid period %q", period)
		}
	}
	if _, err := s.AgentSummaryForMonth(ctx, "a1", "cny", "2026-11"); err == nil {
		t.Fatal("summary accepted lowercase currency")
	}
	if _, err := s.ListDownlinesForMonth(ctx, "a1", "", "2026-11"); err == nil {
		t.Fatal("downlines accepted empty currency")
	}
	if _, err := s.AgentSummaryForMonth(ctx, "missing", "CNY", "2026-11"); !errors.Is(err, ErrNotAgent) {
		t.Fatalf("summary non-agent err=%v", err)
	}
	if _, err := s.ListDownlinesForMonth(ctx, "missing", "CNY", "2026-11"); !errors.Is(err, ErrNotAgent) {
		t.Fatalf("downlines non-agent err=%v", err)
	}
	if _, err := s.ListCommissionRecordsForMonth(ctx, "missing", "2026-11"); !errors.Is(err, ErrNotAgent) {
		t.Fatalf("records non-agent err=%v", err)
	}
}
