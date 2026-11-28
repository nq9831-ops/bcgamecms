package agent

import (
	"context"
	"errors"
	"fmt"
	"math"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestCalculateCommissionRateBoundaries(t *testing.T) {
	for _, tc := range []struct {
		rate int16
		want int64
	}{{0, 0}, {10000, 12345}} {
		got, err := CalculateCommission(
			PeriodTotals{TurnoverMinor: 12345, Currency: "CNY"},
			Plan{Basis: BasisTurnover, RateBP: tc.rate}, 0)
		if err != nil || got.AmountMinor != tc.want {
			t.Fatalf("rate=%d: got=%+v err=%v want=%d", tc.rate, got, err, tc.want)
		}
	}
}

func TestCalculateCommissionBasesAndCarry(t *testing.T) {
	for _, tc := range []struct {
		name      string
		totals    PeriodTotals
		plan      Plan
		carryIn   int64
		wantBase  int64
		wantCarry int64
		want      int64
	}{
		{
			name: "turnover rounds down", totals: PeriodTotals{TurnoverMinor: 1999},
			plan: Plan{Basis: BasisTurnover, RateBP: 1000}, wantBase: 1999, want: 199,
		},
		{
			name: "ngr positive", totals: PeriodTotals{NGRMinor: 1000},
			plan: Plan{Basis: BasisNGR, RateBP: 1000}, wantBase: 1000, want: 100,
		},
		{
			name: "negative ngr carries", totals: PeriodTotals{NGRMinor: -500},
			plan: Plan{Basis: BasisNGR, RateBP: 1000}, carryIn: -200, wantBase: -500, wantCarry: -700,
		},
		{
			name: "carry offsets positive ngr", totals: PeriodTotals{NGRMinor: 500},
			plan: Plan{Basis: BasisNGR, RateBP: 1000}, carryIn: -200, wantBase: 500, want: 30,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CalculateCommission(tc.totals, tc.plan, tc.carryIn)
			if err != nil {
				t.Fatal(err)
			}
			if got.BaseMinor != tc.wantBase || got.CarryInMinor != tc.carryIn || got.CarryOutMinor != tc.wantCarry || got.AmountMinor != tc.want || got.RateBP != tc.plan.RateBP {
				t.Fatalf("got=%+v want base=%d carry=%d amount=%d", got, tc.wantBase, tc.wantCarry, tc.want)
			}
		})
	}
}

func TestCalculateCommissionRejectsInvalidInput(t *testing.T) {
	for _, tc := range []struct {
		name    string
		totals  PeriodTotals
		plan    Plan
		carryIn int64
	}{
		{"negative turnover", PeriodTotals{TurnoverMinor: -1}, Plan{Basis: BasisTurnover}, 0},
		{"unknown basis", PeriodTotals{TurnoverMinor: 1}, Plan{Basis: 0}, 0},
		{"negative rate", PeriodTotals{TurnoverMinor: 1}, Plan{Basis: BasisTurnover, RateBP: -1}, 0},
		{"excessive rate", PeriodTotals{TurnoverMinor: 1}, Plan{Basis: BasisTurnover, RateBP: 10001}, 0},
		{"positive carry", PeriodTotals{NGRMinor: 1}, Plan{Basis: BasisNGR}, 1},
		{"turnover carry", PeriodTotals{TurnoverMinor: 1}, Plan{Basis: BasisTurnover}, -1},
		{"carry underflow", PeriodTotals{NGRMinor: math.MinInt64}, Plan{Basis: BasisNGR}, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := CalculateCommission(tc.totals, tc.plan, tc.carryIn); err == nil {
				t.Fatal("expected invalid input to fail")
			}
		})
	}
}

func insertPlan(t *testing.T, pool *pgxpool.Pool, tenantID string, level, basis, rate int16, effectiveFrom string) {
	t.Helper()
	id := fmt.Sprintf("plan-%s-%d-%d-%s", tenantID, level, basis, effectiveFrom)
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO commission_plans (id, tenant_id, level, basis, rate_bp, effective_from)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		id, tenantID, level, basis, rate, effectiveFrom); err != nil {
		t.Fatalf("insert plan: %v", err)
	}
}

func setAgentBasis(t *testing.T, pool *pgxpool.Pool, tenantID, userID string, basis int16) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
		UPDATE agents SET commission_basis=$3 WHERE tenant_id=$1 AND user_id=$2`,
		tenantID, userID, basis); err != nil {
		t.Fatalf("set agent basis: %v", err)
	}
}

func TestComputeCommissionIsIdempotent(t *testing.T) {
	pool, _, _ := setupAgent(t)
	insertAgent(t, pool, "t1", "a1", "", 1)
	setAgentBasis(t, pool, "t1", "a1", BasisTurnover)
	insertPlan(t, pool, "t1", 1, BasisTurnover, 1000, "2026-11-01T00:00:00Z")
	source := &countingSource{staticSource: staticSource{totals: PeriodTotals{TurnoverMinor: 1999, Currency: "CNY"}}}
	s := NewStore(pool, "t1", source)
	first, err := s.ComputeCommission(context.Background(), "a1", "2026-11")
	if err != nil {
		t.Fatalf("first compute: %v", err)
	}
	source.err = errors.New("source down")
	second, err := s.ComputeCommission(context.Background(), "a1", "2026-11")
	if err != nil || second.ID != first.ID || second.AmountMinor != 199 || source.calls != 1 {
		t.Fatalf("second=%+v first=%+v calls=%d err=%v", second, first, source.calls, err)
	}
	if first.Status != StatusPending || first.RateBP != 1000 || first.Currency != "CNY" {
		t.Fatalf("record=%+v", first)
	}
}

func TestComputeCommissionRetainsISOWeekCompatibility(t *testing.T) {
	pool, _, _ := setupAgent(t)
	insertAgent(t, pool, "t1", "a1", "", 1)
	setAgentBasis(t, pool, "t1", "a1", BasisTurnover)
	insertPlan(t, pool, "t1", 1, BasisTurnover, 1000, "2026-11-23T00:00:00Z")
	source := staticSource{totals: PeriodTotals{TurnoverMinor: 1999, Currency: "CNY"}}
	record, err := NewStore(pool, "t1", source).ComputeCommission(context.Background(), "a1", "2026-W48")
	if err != nil || record.BaseMinor != 1999 || record.AmountMinor != 199 {
		t.Fatalf("weekly record=%+v err=%v want base=1999 amount=199", record, err)
	}
}

func TestComputeCommissionSelectsLevelAndPeriodPlan(t *testing.T) {
	pool, _, _ := setupAgent(t)
	insertAgent(t, pool, "t1", "a0", "", 1)
	setAgentBasis(t, pool, "t1", "a0", BasisTurnover)
	if err := NewStore(pool, "t1", staticSource{}).Bind(context.Background(), "a0", "a1"); err != nil {
		t.Fatal(err)
	}
	setAgentBasis(t, pool, "t1", "a1", BasisTurnover)
	insertPlan(t, pool, "t1", 1, BasisTurnover, 1000, "2026-10-01T00:00:00Z")
	insertPlan(t, pool, "t1", 1, BasisTurnover, 2000, "2026-11-01T00:00:00Z")
	insertPlan(t, pool, "t1", 2, BasisTurnover, 500, "2026-10-01T00:00:00Z")
	s := NewStore(pool, "t1", staticSource{totals: PeriodTotals{TurnoverMinor: 1000, Currency: "CNY"}})
	current, err := s.ComputeCommission(context.Background(), "a0", "2026-11")
	if err != nil || current.RateBP != 2000 || current.AmountMinor != 200 {
		t.Fatalf("current=%+v err=%v", current, err)
	}
	previous, err := s.ComputeCommission(context.Background(), "a0", "2026-10")
	if err != nil || previous.RateBP != 1000 || previous.AmountMinor != 100 {
		t.Fatalf("previous=%+v err=%v", previous, err)
	}
	child, err := s.ComputeCommission(context.Background(), "a1", "2026-11")
	if err != nil || child.RateBP != 500 || child.AmountMinor != 50 {
		t.Fatalf("child=%+v err=%v", child, err)
	}
}

func TestComputeCommissionCarriesNegativeNGR(t *testing.T) {
	pool, _, _ := setupAgent(t)
	insertAgent(t, pool, "t1", "a1", "", 1)
	setAgentBasis(t, pool, "t1", "a1", BasisNGR)
	insertPlan(t, pool, "t1", 1, BasisNGR, 1000, "2026-11-01T00:00:00Z")
	source := &countingSource{}
	s := NewStore(pool, "t1", source)
	source.totals = PeriodTotals{NGRMinor: -500, Currency: "CNY"}
	first, err := s.ComputeCommission(context.Background(), "a1", "2026-11")
	if err != nil || first.AmountMinor != 0 || first.CarryOutMinor != -500 {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	source.totals.NGRMinor = 500
	second, err := s.ComputeCommission(context.Background(), "a1", "2026-12")
	if err != nil || second.CarryInMinor != -500 || second.AmountMinor != 0 || second.CarryOutMinor != 0 {
		t.Fatalf("second=%+v err=%v", second, err)
	}
	source.totals.NGRMinor = 1000
	third, err := s.ComputeCommission(context.Background(), "a1", "2027-01")
	if err != nil || third.CarryInMinor != 0 || third.AmountMinor != 100 {
		t.Fatalf("third=%+v err=%v", third, err)
	}
}

func TestComputeCommissionRejectsInvalidInputsWithoutRecord(t *testing.T) {
	pool, _, _ := setupAgent(t)
	insertAgent(t, pool, "t1", "a1", "", 1)
	insertPlan(t, pool, "t1", 1, BasisTurnover, 1000, "2026-11-01T00:00:00Z")
	for _, tc := range []struct {
		name   string
		source CommissionSource
		period string
	}{
		{"invalid period", staticSource{totals: PeriodTotals{TurnoverMinor: 1, Currency: "CNY"}}, "not-a-period"},
		{"invalid currency", staticSource{totals: PeriodTotals{TurnoverMinor: 1, Currency: "cny"}}, "2026-11"},
		{"source error", staticSource{err: errors.New("source down")}, "2026-11"},
		{"missing source", nil, "2026-11"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewStore(pool, "t1", tc.source).ComputeCommission(context.Background(), "a1", tc.period); err == nil {
				t.Fatal("expected compute to fail")
			}
			var count int
			if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM commission_records`).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != 0 {
				t.Fatalf("record count = %d", count)
			}
		})
	}
}

func TestComputeCommissionSeparatesCurrencyCarry(t *testing.T) {
	pool, _, _ := setupAgent(t)
	insertAgent(t, pool, "t1", "a1", "", 1)
	setAgentBasis(t, pool, "t1", "a1", BasisNGR)
	insertPlan(t, pool, "t1", 1, BasisNGR, 1000, "2026-11-01T00:00:00Z")
	source := &countingSource{}
	source.totals = PeriodTotals{NGRMinor: -500, Currency: "CNY"}
	s := NewStore(pool, "t1", source)

	cny, err := s.ComputeCommission(context.Background(), "a1", "2026-11", "CNY")
	if err != nil || cny.Currency != "CNY" || cny.CarryOutMinor != -500 {
		t.Fatalf("CNY W48=%+v err=%v", cny, err)
	}
	source.totals = PeriodTotals{NGRMinor: -200, Currency: "USD"}
	usd, err := s.ComputeCommission(context.Background(), "a1", "2026-11", "USD")
	if err != nil || usd.Currency != "USD" || usd.CarryOutMinor != -200 {
		t.Fatalf("USD W48=%+v err=%v", usd, err)
	}

	source.totals = PeriodTotals{NGRMinor: 500, Currency: "CNY"}
	cny, err = s.ComputeCommission(context.Background(), "a1", "2026-12", "CNY")
	if err != nil || cny.CarryInMinor != -500 || cny.AmountMinor != 0 || cny.CarryOutMinor != 0 {
		t.Fatalf("CNY W49=%+v err=%v", cny, err)
	}
	source.totals = PeriodTotals{NGRMinor: 200, Currency: "USD"}
	usd, err = s.ComputeCommission(context.Background(), "a1", "2026-12", "USD")
	if err != nil || usd.CarryInMinor != -200 || usd.AmountMinor != 0 || usd.CarryOutMinor != 0 {
		t.Fatalf("USD W49=%+v err=%v", usd, err)
	}
}

func TestComputeCommissionRejectsOutOfOrderNGRAfterHistory(t *testing.T) {
	pool, _, _ := setupAgent(t)
	insertAgent(t, pool, "t1", "a1", "", 1)
	setAgentBasis(t, pool, "t1", "a1", BasisNGR)
	insertPlan(t, pool, "t1", 1, BasisNGR, 1000, "2026-11-01T00:00:00Z")
	source := &countingSource{}
	source.totals = PeriodTotals{NGRMinor: -500, Currency: "CNY"}
	s := NewStore(pool, "t1", source)
	if _, err := s.ComputeCommission(context.Background(), "a1", "2026-11"); err != nil {
		t.Fatal(err)
	}
	source.totals.NGRMinor = 500
	if _, err := s.ComputeCommission(context.Background(), "a1", "2027-01"); err == nil {
		t.Fatal("expected a missing NGR period to block out-of-order computation")
	}
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM commission_records WHERE period='2027-01'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("out-of-order record count = %d", count)
	}
}

func TestComputeCommissionRejectsInactiveAgentAndMissingPlan(t *testing.T) {
	pool, _, _ := setupAgent(t)
	insertAgent(t, pool, "t1", "a1", "", 2)
	source := staticSource{totals: PeriodTotals{TurnoverMinor: 100, Currency: "CNY"}}
	if _, err := NewStore(pool, "t1", source).ComputeCommission(context.Background(), "a1", "2026-11"); err == nil {
		t.Fatal("expected inactive agent to fail")
	}
	insertAgent(t, pool, "t1", "a2", "", 1)
	if _, err := NewStore(pool, "t1", source).ComputeCommission(context.Background(), "a2", "2026-11"); err == nil {
		t.Fatal("expected missing plan to fail")
	}
}
