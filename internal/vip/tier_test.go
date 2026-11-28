package vip

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func seedTiers(t *testing.T, pool *pgxpool.Pool, tenantID string) {
	t.Helper()
	for _, tier := range []struct {
		level    int16
		name     string
		min      int64
		rebateBP int16
	}{{0, "普通", 0, 0}, {1, "铜", 1000, 500}, {2, "银", 5000, 1000}} {
		if _, err := pool.Exec(context.Background(), `
			INSERT INTO vip_tiers (tenant_id, level, name, min_turnover_minor, rebate_bp, benefits)
			VALUES ($1,$2,$3,$4,$5,'{}'::jsonb)`,
			tenantID, tier.level, tier.name, tier.min, tier.rebateBP); err != nil {
			t.Fatalf("seed tier %d: %v", tier.level, err)
		}
	}
}

func queryMember(t *testing.T, pool *pgxpool.Pool, tenantID, userID string) Member {
	t.Helper()
	var member Member
	if err := pool.QueryRow(context.Background(), `
		SELECT user_id, level, turnover_minor, currency FROM vip_members
		WHERE tenant_id=$1 AND user_id=$2`, tenantID, userID).
		Scan(&member.UserID, &member.Level, &member.TurnoverMinor, &member.Currency); err != nil {
		t.Fatalf("query member: %v", err)
	}
	return member
}

func TestEvaluateTierBoundariesNeverDowngrade(t *testing.T) {
	pool, _, _ := setupVIP(t)
	seedTiers(t, pool, "t1")
	s := NewStore(pool, "t1")
	for _, tc := range []struct {
		turnover int64
		level    int16
	}{{999, 0}, {1000, 1}, {5000, 2}, {1000, 2}} {
		got, err := s.EvaluateTier(context.Background(), "u1", tc.turnover)
		if err != nil || got.Level != tc.level {
			t.Fatalf("turnover=%d: %+v %v", tc.turnover, got, err)
		}
	}
	stored := queryMember(t, pool, "t1", "u1")
	if stored.TurnoverMinor != 5000 || stored.Level != 2 || stored.Currency != "CNY" {
		t.Fatalf("stored=%+v", stored)
	}
}

func TestEvaluateTierRejectsNegativeTurnover(t *testing.T) {
	pool, _, _ := setupVIP(t)
	seedTiers(t, pool, "t1")
	if _, err := NewStore(pool, "t1").EvaluateTier(context.Background(), "u1", -1); err == nil {
		t.Fatal("expected negative turnover to fail")
	}
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM vip_members`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("member count = %d", count)
	}
}

func TestEvaluateTierRequiresBaseTier(t *testing.T) {
	pool, _, _ := setupVIP(t)
	if _, err := NewStore(pool, "t1").EvaluateTier(context.Background(), "u1", 0); err == nil {
		t.Fatal("expected missing base tier to fail")
	}
}

func TestEvaluateTierIsTenantScoped(t *testing.T) {
	pool, _, _ := setupVIP(t)
	seedTiers(t, pool, "t1")
	seedTiers(t, pool, "t2")
	if _, err := NewStore(pool, "t1").EvaluateTier(context.Background(), "u1", 5000); err != nil {
		t.Fatal(err)
	}
	got, err := NewStore(pool, "t2").EvaluateTier(context.Background(), "u1", 999)
	if err != nil || got.Level != 0 {
		t.Fatalf("tenant two member=%+v err=%v", got, err)
	}
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM vip_members WHERE user_id='u1'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("member count = %d, want 2", count)
	}
}

func TestEvaluateTierConcurrentUpdatesKeepMaximum(t *testing.T) {
	pool, _, _ := setupVIP(t)
	seedTiers(t, pool, "t1")
	s := NewStore(pool, "t1")
	results := make(chan error, 2)
	for _, turnover := range []int64{1000, 5000} {
		go func(value int64) {
			_, err := s.EvaluateTier(context.Background(), "u1", value)
			results <- err
		}(turnover)
	}
	for i := 0; i < 2; i++ {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	member := queryMember(t, pool, "t1", "u1")
	if member.Level != 2 || member.TurnoverMinor != 5000 {
		t.Fatalf("member=%+v", member)
	}
}

func TestEvaluateTierUsesExplicitCurrencyAndRejectsChange(t *testing.T) {
	pool, _, _ := setupVIP(t)
	seedTiers(t, pool, "t1")
	s := NewStore(pool, "t1")
	got, err := s.EvaluateTier(context.Background(), "u1", 1000, "USD")
	if err != nil || got.Currency != "USD" {
		t.Fatalf("member=%+v err=%v", got, err)
	}
	if _, err := s.EvaluateTier(context.Background(), "u1", 2000, "CNY"); err == nil {
		t.Fatal("expected a member currency change to fail")
	}
	stored := queryMember(t, pool, "t1", "u1")
	if stored.Currency != "USD" || stored.TurnoverMinor != 1000 {
		t.Fatalf("stored=%+v", stored)
	}
}

func TestEvaluateTierConcurrentFirstUpdate(t *testing.T) {
	pool, _, _ := setupVIP(t)
	seedTiers(t, pool, "t1")
	s := NewStore(pool, "t1")
	start := make(chan struct{})
	results := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func(value int64) {
			<-start
			_, err := s.EvaluateTier(context.Background(), "u1", value)
			results <- err
		}(int64(1000 + i*1000))
	}
	close(start)
	for i := 0; i < 8; i++ {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	member := queryMember(t, pool, "t1", "u1")
	if member.Level != 2 || member.TurnoverMinor != 8000 {
		t.Fatalf("member=%+v", member)
	}
}
