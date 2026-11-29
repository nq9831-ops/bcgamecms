package vip

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

const vipBetsDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=w29_vip_game"

func setupMonthlySummary(t *testing.T) (*pgxpool.Pool, *pgxpool.Pool) {
	t.Helper()
	pool, _, _ := setupVIP(t)
	betsPool := mustPool(t, os.Getenv("TEST_VIP_BETS_DATABASE_URL"), vipBetsDSN)
	ctx := context.Background()
	if _, err := betsPool.Exec(ctx, `DROP SCHEMA IF EXISTS w29_vip_game CASCADE; CREATE SCHEMA w29_vip_game;`); err != nil {
		betsPool.Close()
		t.Fatalf("reset w29_vip_game schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = betsPool.Exec(ctx, `DROP SCHEMA IF EXISTS w29_vip_game CASCADE`)
		betsPool.Close()
	})
	runMigration(t, betsPool, "../../db/game/migrations/001_init.sql")
	return pool, betsPool
}

func seedMonthlySummary(t *testing.T) (*pgxpool.Pool, *pgxpool.Pool) {
	t.Helper()
	pool, betsPool := setupMonthlySummary(t)
	seedTiers(t, pool, "t1")
	seedTiers(t, pool, "t2")
	for _, member := range []struct {
		tenant   string
		user     string
		currency string
	}{
		{"t1", "u1", "CNY"},
		{"t1", "u2", "CNY"},
		{"t1", "usd-user", "USD"},
		{"t2", "u1", "CNY"},
	} {
		if _, err := NewStore(pool, member.tenant).EvaluateTier(context.Background(), member.user, 5000, member.currency); err != nil {
			t.Fatalf("seed member %s/%s: %v", member.tenant, member.user, err)
		}
	}
	return pool, betsPool
}

func insertMonthlyBet(t *testing.T, pool *pgxpool.Pool, id, tenantID, userID, currency string, stake int64, status int16, placedAt string, settledAt any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO bets
			(id,tenant_id,user_id,round_id,game_id,table_id,currency,total_stake_minor,odds_snapshot,status,placed_at,settled_at)
		VALUES ($1,$2,$3,'round-'||$1,'dice','table-1',$4,$5,'{}'::jsonb,$6,$7,$8)`,
		id, tenantID, userID, currency, stake, status, placedAt, settledAt); err != nil {
		t.Fatalf("insert bet %s: %v", id, err)
	}
}

func insertMonthlyRebate(t *testing.T, pool *pgxpool.Pool, betID, tenantID, userID, currency string, amount int64, status int16, createdAt string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO rebate_records
			(tenant_id,bet_id,user_id,currency,stake_minor,rate_bp,amount_minor,status,created_at)
		VALUES ($1,$2,$3,$4,100,500,$5,$6,$7)`,
		tenantID, betID, userID, currency, amount, status, createdAt); err != nil {
		t.Fatalf("insert rebate %s/%s: %v", tenantID, betID, err)
	}
}

func TestMonthlySummaryUsesUTCSettlementMonthAndCreationMonth(t *testing.T) {
	pool, betsPool := seedMonthlySummary(t)
	ctx := context.Background()
	for _, bet := range []struct {
		id        string
		tenant    string
		user      string
		currency  string
		stake     int64
		status    int16
		placedAt  string
		settledAt any
	}{
		{"oct-last", "t1", "u1", "CNY", 6_000_000_000, 4, "2025-10-01T00:00:00Z", "2025-10-31T23:59:59.999999Z"},
		{"nov-first", "t1", "u1", "CNY", 3_000_000_000, 4, "2025-10-15T00:00:00Z", "2025-11-01T00:00:00Z"},
		{"nov-mid", "t1", "u1", "CNY", 4_000_000_000, 4, "2025-12-01T00:00:00Z", "2025-11-15T12:00:00Z"},
		{"nov-last", "t1", "u1", "CNY", 5_000_000_000, 4, "2025-11-01T00:00:00Z", "2025-11-30T23:59:59.999999Z"},
		{"dec-first", "t1", "u1", "CNY", 7_000_000_000, 4, "2025-11-01T00:00:00Z", "2025-12-01T00:00:00Z"},
		{"unsettled", "t1", "u1", "CNY", 8_000_000_000, 2, "2025-11-01T00:00:00Z", "2025-11-15T12:00:00Z"},
		{"no-settlement", "t1", "u1", "CNY", 9_000_000_000, 4, "2025-11-01T00:00:00Z", nil},
		{"other-user", "t1", "u2", "CNY", 10_000_000_000, 4, "2025-11-01T00:00:00Z", "2025-11-15T12:00:00Z"},
		{"other-tenant", "t2", "u1", "CNY", 11_000_000_000, 4, "2025-11-01T00:00:00Z", "2025-11-15T12:00:00Z"},
		{"other-currency", "t1", "usd-user", "USD", 12_000_000_000, 4, "2025-11-01T00:00:00Z", "2025-11-15T12:00:00Z"},
	} {
		insertMonthlyBet(t, betsPool, bet.id, bet.tenant, bet.user, bet.currency, bet.stake, bet.status, bet.placedAt, bet.settledAt)
	}
	for _, rebate := range []struct {
		betID     string
		tenant    string
		user      string
		currency  string
		amount    int64
		status    int16
		createdAt string
	}{
		{"oct-rebate", "t1", "u1", "CNY", 1_000_000_000, RebateSettled, "2025-10-31T23:59:59.999999Z"},
		{"nov-first-rebate", "t1", "u1", "CNY", 2_000_000_000, RebateSettled, "2025-11-01T00:00:00Z"},
		{"nov-last-rebate", "t1", "u1", "CNY", 3_000_000_000, RebateSettled, "2025-11-30T23:59:59.999999Z"},
		{"pending-rebate", "t1", "u1", "CNY", 4_000_000_000, RebatePending, "2025-11-15T12:00:00Z"},
		{"dec-first", "t1", "u1", "CNY", 5_000_000_000, RebateSettled, "2025-11-15T12:00:00Z"},
		{"dec-rebate", "t1", "u1", "CNY", 6_000_000_000, RebateSettled, "2025-12-01T00:00:00Z"},
		{"other-user-rebate", "t1", "u2", "CNY", 7_000_000_000, RebateSettled, "2025-11-15T12:00:00Z"},
		{"other-tenant-rebate", "t2", "u1", "CNY", 8_000_000_000, RebateSettled, "2025-11-15T12:00:00Z"},
		{"other-currency-rebate", "t1", "usd-user", "USD", 9_000_000_000, RebateSettled, "2025-11-15T12:00:00Z"},
	} {
		insertMonthlyRebate(t, pool, rebate.betID, rebate.tenant, rebate.user, rebate.currency, rebate.amount, rebate.status, rebate.createdAt)
	}

	store := NewStoreWithBets(pool, betsPool, "t1")
	for _, tc := range []struct {
		period string
		growth int64
		rebate int64
	}{
		{"2025-10", 6_000_000_000, 1_000_000_000},
		{"2025-11", 12_000_000_000, 10_000_000_000},
		{"2025-12", 7_000_000_000, 6_000_000_000},
		{"2026-01", 0, 0},
	} {
		got, err := store.MonthlySummary(ctx, "u1", "CNY", tc.period)
		if err != nil {
			t.Fatalf("summary %s: %v", tc.period, err)
		}
		want := MonthlySummary{Period: tc.period, GrowthMinor: tc.growth, RebateMinor: tc.rebate, Currency: "CNY"}
		if got != want {
			t.Fatalf("summary %s = %+v, want %+v", tc.period, got, want)
		}
	}
	member, err := store.GetMember(ctx, "u1")
	if err != nil || member.TurnoverMinor != 5000 {
		t.Fatalf("cumulative member changed: %+v err=%v", member, err)
	}

	otherTenant, err := NewStoreWithBets(pool, betsPool, "t2").MonthlySummary(ctx, "u1", "CNY", "2025-11")
	if err != nil || otherTenant.GrowthMinor != 11_000_000_000 || otherTenant.RebateMinor != 8_000_000_000 {
		t.Fatalf("other tenant summary = %+v err=%v", otherTenant, err)
	}
	otherCurrency, err := store.MonthlySummary(ctx, "usd-user", "USD", "2025-11")
	if err != nil || otherCurrency.GrowthMinor != 12_000_000_000 || otherCurrency.RebateMinor != 9_000_000_000 {
		t.Fatalf("other currency summary = %+v err=%v", otherCurrency, err)
	}
}

func TestMonthlySummaryWithoutBetsPoolReturnsRebateAndExplicitError(t *testing.T) {
	pool, _ := seedMonthlySummary(t)
	insertMonthlyRebate(t, pool, "nov-rebate", "t1", "u1", "CNY", 42, RebateSettled, "2025-11-15T12:00:00Z")

	got, err := NewStore(pool, "t1").MonthlySummary(context.Background(), "u1", "CNY", "2025-11")
	if !errors.Is(err, ErrBetsPoolRequired) {
		t.Fatalf("err=%v want ErrBetsPoolRequired", err)
	}
	want := MonthlySummary{Period: "2025-11", RebateMinor: 42, Currency: "CNY"}
	if got != want {
		t.Fatalf("partial summary = %+v, want %+v", got, want)
	}
}

func TestMonthlySummaryRejectsInvalidInputs(t *testing.T) {
	pool, betsPool := seedMonthlySummary(t)
	store := NewStoreWithBets(pool, betsPool, "t1")
	for _, period := range []string{"", "2025-1", "2025-00", "2025-13", "2025-11-01", "202511", "2025-11x", " 2025-11", "2025-11 "} {
		if _, err := store.MonthlySummary(context.Background(), "u1", "CNY", period); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("period %q err=%v want ErrInvalidArgument", period, err)
		}
	}
	if _, err := store.MonthlySummary(context.Background(), "", "CNY", "2025-11"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("empty user err=%v want ErrInvalidArgument", err)
	}
	for _, currency := range []string{"", "cny", "CN", "TOOLONGCURRENCY"} {
		if _, err := store.MonthlySummary(context.Background(), "u1", currency, "2025-11"); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("currency %q err=%v want ErrInvalidArgument", currency, err)
		}
	}
}
