package risk

import (
	"context"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const riskDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=adm_risk"

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(now time.Time) *fakeClock {
	return &fakeClock{now: now}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Set(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

func setupRisk(t *testing.T) (*Store, *pgxpool.Pool) {
	t.Helper()
	dsn := os.Getenv("TEST_RISK_DATABASE_URL")
	if dsn == "" {
		dsn = riskDSN
	}
	pool, err := pgxpool.New(context.Background(), riskTestDSN(t, dsn))
	if err != nil {
		t.Fatalf("connect to risk test database: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		pool.Close()
		t.Fatalf("ping risk test database: %v", err)
	}
	t.Cleanup(pool.Close)

	ctx := context.Background()
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS adm_risk CASCADE; CREATE SCHEMA adm_risk;"); err != nil {
		t.Fatalf("reset risk schema: %v", err)
	}
	runMigration(t, pool, "../../db/risk/migrations/001_init.sql")
	runMigration(t, pool, "../../db/risk/migrations/002_rule_management.sql")
	return NewStore(pool), pool
}

func riskTestDSN(t *testing.T, raw string) string {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse risk test DSN: %v", err)
	}
	query := parsed.Query()
	query.Set("search_path", "adm_risk")
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func runMigration(t *testing.T, pool *pgxpool.Pool, path string) {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read migration %s: %v", path, err)
	}
	if _, err := pool.Exec(context.Background(), string(content)); err != nil {
		t.Fatalf("apply migration %s: %v", path, err)
	}
}

func validRequest() Request {
	return Request{
		TenantID:    "tenant-1",
		UserID:      "user-1",
		IP:          "203.0.113.10",
		DeviceID:    "device-1",
		Scene:       "withdraw",
		AmountMinor: 1000,
		Currency:    "CNY",
	}
}

func seedEvent(t *testing.T, pool *pgxpool.Pool, req Request, occurredAt time.Time) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO risk_events (tenant_id, user_id, ip, device_id, scene, amount_minor, currency, occurred_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		req.TenantID, req.UserID, req.IP, req.DeviceID, req.Scene, req.AmountMinor, req.Currency, occurredAt)
	if err != nil {
		t.Fatalf("seed risk event: %v", err)
	}
}

type ruleParams struct {
	TenantID       string
	Code           string
	RuleType       string
	Scene          string
	SubjectType    string
	ThresholdMinor *int64
	ThresholdCount *int64
	WindowSeconds  *int64
	MatchValue     string
	Action         Action
	Score          int
	Enabled        bool
}

func pointer[T any](value T) *T { return &value }

func nullableInt(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func addRule(t *testing.T, pool *pgxpool.Pool, params ruleParams) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO risk_rules (
			tenant_id, code, rule_type, scene, subject_type, threshold_minor,
			threshold_count, window_seconds, match_value, action, score, enabled
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		RETURNING id`,
		params.TenantID, params.Code, params.RuleType, params.Scene, nullableString(params.SubjectType),
		nullableInt(params.ThresholdMinor), nullableInt(params.ThresholdCount), nullableInt(params.WindowSeconds),
		nullableString(params.MatchValue), params.Action, params.Score, params.Enabled,
	).Scan(&id); err != nil {
		t.Fatalf("insert risk rule: %v", err)
	}
	return id
}

func countDecisions(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM risk_decisions").Scan(&count); err != nil {
		t.Fatalf("count decisions: %v", err)
	}
	return count
}
