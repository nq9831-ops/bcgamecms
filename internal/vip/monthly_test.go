package vip

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const vipGameDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=w29_vip_game,vip"

func setupVIPGame(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := vipGameDSN
	if configured := os.Getenv("TEST_VIP_GAME_DATABASE_URL"); configured != "" {
		dsn = configured
	}
	pool := mustPool(t, "", dsn)
	t.Cleanup(pool.Close)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `DROP SCHEMA IF EXISTS w29_vip_game CASCADE; CREATE SCHEMA w29_vip_game;`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		CREATE TABLE w29_vip_game.bets (
			id text PRIMARY KEY, tenant_id text NOT NULL, user_id text NOT NULL,
			status smallint NOT NULL, currency text NOT NULL,
			total_stake_minor bigint NOT NULL, total_payout_minor bigint,
			settled_at timestamptz
		)`); err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestMonthlySummaryAggregatesSettledGrowthAndRebates(t *testing.T) {
	pool, _, _ := setupVIP(t)
	bets := setupVIPGame(t)
	ctx := context.Background()
	seedTiers(t, pool, "t1")
	seedTiers(t, pool, "t2")
	if _, err := NewStore(pool, "t1").EvaluateTier(ctx, "u1", 5000); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(pool, "t1").EvaluateTier(ctx, "u2", 1000); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(pool, "t2").EvaluateTier(ctx, "u1", 1000, "USD"); err != nil {
		t.Fatal(err)
	}
	seedBet := func(id, tenantID, userID, currency string, status int16, settledAt time.Time, stake int64) {
		t.Helper()
		if _, err := bets.Exec(ctx, `
			INSERT INTO bets (id,tenant_id,user_id,status,currency,total_stake_minor,total_payout_minor,settled_at)
			VALUES ($1,$2,$3,$4,$5,$6,0,$7)`, id, tenantID, userID, status, currency, stake, settledAt); err != nil {
			t.Fatal(err)
		}
	}
	seedBet("nov-start", "t1", "u1", "CNY", 4, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), 1000)
	seedBet("nov-offset", "t1", "u1", "CNY", 4, time.Date(2026, 10, 31, 19, 0, 0, 0, time.FixedZone("EST", -5*60*60)), 500)
	seedBet("nov-end", "t1", "u1", "CNY", 4, time.Date(2026, 11, 30, 23, 59, 59, 999999999, time.UTC), 2000)
	seedBet("outside-local", "t1", "u1", "CNY", 4, time.Date(2026, 11, 1, 7, 59, 59, 0, time.FixedZone("CST", 8*60*60)), 4000)
	seedBet("dec-start", "t1", "u1", "CNY", 4, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), 8000)
	seedBet("unsettled", "t1", "u1", "CNY", 3, time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC), 16000)
	seedBet("other-user", "t1", "u2", "CNY", 4, time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC), 32000)
	seedBet("other-tenant", "t2", "u1", "CNY", 4, time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC), 64000)
	seedBet("other-currency", "t1", "u1", "USD", 4, time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC), 128000)

	if _, err := pool.Exec(ctx, `
		INSERT INTO rebate_records
			(tenant_id,bet_id,user_id,currency,stake_minor,rate_bp,amount_minor,status,journal_no,created_at)
		VALUES
			('t1','rebate-nov','u1','CNY',1000,1000,100,2,'rebate:rebate-nov','2026-11-15T00:00:00Z'),
			('t1','rebate-pending','u1','CNY',2000,1000,200,1,NULL,'2026-11-15T00:00:00Z'),
			('t1','rebate-dec','u1','CNY',4000,1000,400,2,'rebate:rebate-dec','2026-12-01T00:00:00Z'),
			('t1','rebate-oct','u1','CNY',8000,1000,800,2,'rebate:rebate-oct','2026-10-31T23:59:59Z'),
			('t1','rebate-usd','u1','USD',16000,1000,1600,2,'rebate:rebate-usd','2026-11-15T00:00:00Z'),
			('t1','rebate-user','u2','CNY',32000,1000,3200,2,'rebate:rebate-user','2026-11-15T00:00:00Z'),
			('t2','rebate-tenant','u1','CNY',64000,1000,6400,2,'rebate:rebate-tenant','2026-11-15T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}

	s := NewStoreWithBets(pool, bets, "t1")
	got, err := s.MonthlySummary(ctx, "u1", "CNY", "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	want := MonthlySummary{Period: "2026-11", GrowthMinor: 3500, RebateMinor: 100, Currency: "CNY"}
	if got != want {
		t.Fatalf("summary=%+v want %+v", got, want)
	}
	member, err := s.GetMember(ctx, "u1")
	if err != nil || member.TurnoverMinor != 5000 || member.Level != 2 {
		t.Fatalf("monthly read changed member=%+v err=%v", member, err)
	}

	empty, err := s.MonthlySummary(ctx, "u1", "CNY", "2025-01")
	if err != nil || empty != (MonthlySummary{Period: "2025-01", Currency: "CNY"}) {
		t.Fatalf("empty=%+v err=%v want zero minor amounts", empty, err)
	}
	usd, err := s.MonthlySummary(ctx, "u1", "USD", "2026-11")
	if err != nil || usd.GrowthMinor != 128000 || usd.RebateMinor != 1600 {
		t.Fatalf("usd=%+v err=%v want growth=128000 rebate=1600", usd, err)
	}

	rebatesOnly, err := NewStore(pool, "t1").MonthlySummary(ctx, "u1", "CNY", "2026-11")
	if !errors.Is(err, ErrBetsPoolRequired) || rebatesOnly.RebateMinor != 100 || rebatesOnly.GrowthMinor != 0 {
		t.Fatalf("without bets=%+v err=%v want rebate and ErrBetsPoolRequired", rebatesOnly, err)
	}
}

func TestMonthlySummaryValidatesArguments(t *testing.T) {
	pool, _, _ := setupVIP(t)
	bets := setupVIPGame(t)
	s := NewStoreWithBets(pool, bets, "t1")
	ctx := context.Background()
	if _, err := s.MonthlySummary(ctx, "", "CNY", "2026-11"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("empty user err=%v want ErrInvalidArgument", err)
	}
	for _, currency := range []string{"", "cny", "CN", "TOOLONGCURRENCY"} {
		if _, err := s.MonthlySummary(ctx, "u1", currency, "2026-11"); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("currency %q err=%v want ErrInvalidArgument", currency, err)
		}
	}
	for _, period := range []string{"", "2026-1", "2026-13", "2026-00", "not-a-month", "2026-W47", "0000-01"} {
		if _, err := s.MonthlySummary(ctx, "u1", "CNY", period); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("period %q err=%v want ErrInvalidArgument", period, err)
		}
	}
}
