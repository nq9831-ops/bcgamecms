package agent

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

type staticSource struct {
	totals PeriodTotals
	err    error
}

func (s staticSource) Aggregate(context.Context, string, string, string) (PeriodTotals, error) {
	return s.totals, s.err
}

type countingSource struct {
	staticSource
	calls int
}

func (s *countingSource) Aggregate(ctx context.Context, tenantID, agentID, period string) (PeriodTotals, error) {
	s.calls++
	return s.staticSource.Aggregate(ctx, tenantID, agentID, period)
}

func insertAgent(t *testing.T, pool *pgxpool.Pool, tenantID, userID, parentID string, status int16) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO agents (tenant_id, user_id, parent_id, code, status)
		VALUES ($1, $2, NULLIF($3, ''), $4, $5)`,
		tenantID, userID, parentID, fmt.Sprintf("code-%s", userID), status); err != nil {
		t.Fatalf("insert agent %s: %v", userID, err)
	}
}

func TestBindIsIdempotentAndImmutable(t *testing.T) {
	pool, _, _ := setupAgent(t)
	insertAgent(t, pool, "t1", "a1", "", 1)
	s := NewStore(pool, "t1", staticSource{})
	ctx := context.Background()
	if err := s.Bind(ctx, "a1", "a2"); err != nil {
		t.Fatalf("first bind: %v", err)
	}
	var code string
	if err := pool.QueryRow(ctx, `SELECT code FROM agents WHERE tenant_id='t1' AND user_id='a2'`).Scan(&code); err != nil {
		t.Fatal(err)
	}
	if len(code) < 6 || len(code) > 10 {
		t.Fatalf("code length = %d", len(code))
	}
	if err := s.Bind(ctx, "a1", "a2"); err != nil {
		t.Fatalf("repeat bind: %v", err)
	}
	var repeatedCode string
	if err := pool.QueryRow(ctx, `SELECT code FROM agents WHERE tenant_id='t1' AND user_id='a2'`).Scan(&repeatedCode); err != nil {
		t.Fatal(err)
	}
	if repeatedCode != code {
		t.Fatalf("code changed from %s to %s", code, repeatedCode)
	}
	insertAgent(t, pool, "t1", "a3", "", 1)
	if err := s.Bind(ctx, "a3", "a2"); err == nil {
		t.Fatal("expected rebinding to fail")
	}
	var parent string
	if err := pool.QueryRow(ctx, `SELECT parent_id FROM agents WHERE tenant_id='t1' AND user_id='a2'`).Scan(&parent); err != nil {
		t.Fatal(err)
	}
	if parent != "a1" {
		t.Fatalf("parent = %s, want a1", parent)
	}
}

func TestBindRejectsSelfReferral(t *testing.T) {
	pool, _, _ := setupAgent(t)
	insertAgent(t, pool, "t1", "a1", "", 1)
	s := NewStore(pool, "t1", staticSource{})
	if err := s.Bind(context.Background(), "a1", "a1"); err == nil {
		t.Fatal("expected self referral to fail")
	}
}

func TestBindRejectsMissingOrInactiveParent(t *testing.T) {
	pool, _, _ := setupAgent(t)
	s := NewStore(pool, "t1", staticSource{})
	if err := s.Bind(context.Background(), "missing", "a1"); err == nil {
		t.Fatal("expected missing parent to fail")
	}
	insertAgent(t, pool, "t1", "a1", "", 2)
	if err := s.Bind(context.Background(), "a1", "a2"); err == nil {
		t.Fatal("expected inactive parent to fail")
	}
}

func TestBindEnforcesMaximumDepth(t *testing.T) {
	pool, _, _ := setupAgent(t)
	insertAgent(t, pool, "t1", "a0", "", 1)
	s := NewStore(pool, "t1", staticSource{})
	ctx := context.Background()
	for i := 1; i < MaxDepth; i++ {
		if err := s.Bind(ctx, fmt.Sprintf("a%d", i-1), fmt.Sprintf("a%d", i)); err != nil {
			t.Fatalf("bind depth %d: %v", i+1, err)
		}
	}
	if err := s.Bind(ctx, "a5", "a6"); err == nil {
		t.Fatal("expected depth six to fail")
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM agents WHERE tenant_id='t1' AND user_id='a6'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("rejected child was inserted")
	}
}

func TestValidateParentChainRejectsCycle(t *testing.T) {
	pool, _, _ := setupAgent(t)
	insertAgent(t, pool, "t1", "a1", "", 1)
	insertAgent(t, pool, "t1", "a2", "", 1)
	tx, err := pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(context.Background(), `UPDATE agents SET parent_id='a2' WHERE tenant_id='t1' AND user_id='a1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(context.Background(), `UPDATE agents SET parent_id='a1' WHERE tenant_id='t1' AND user_id='a2'`); err != nil {
		t.Fatal(err)
	}
	if _, err := validateParentChain(context.Background(), tx, "t1", "a1", "a2"); err == nil {
		t.Fatal("expected cycle to fail")
	}
}
