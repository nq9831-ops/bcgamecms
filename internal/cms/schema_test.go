package cms

import (
	"context"
	"testing"
	"time"
)

func TestImpressionDedupesPerUserContentDay(t *testing.T) {
	pool, _ := newTestEnv(t)
	ctx := context.Background()
	insert := `INSERT INTO content_impressions (tenant_id,user_id,content_id,action,day)
		VALUES ('t1','u1','c1','impression', DATE '2026-12-01')`
	if _, err := pool.Exec(ctx, insert); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, insert); err == nil {
		t.Fatal("expected daily dedupe unique index to reject duplicate")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO content_impressions (tenant_id,user_id,content_id,action,day)
		VALUES ('t1','u1','c1','click', DATE '2026-12-01')`); err != nil {
		t.Fatalf("different action must be allowed: %v", err)
	}
}

func TestLegalDocumentVersionUnique(t *testing.T) {
	pool, _ := newTestEnv(t)
	ctx := context.Background()
	insert := `INSERT INTO legal_documents (id,tenant_id,kind,locale,version,body_md,effective_at)
		VALUES ($1,'t1','terms','zh-CN','v1','# 条款', $2)`
	now := time.Now().UTC()
	if _, err := pool.Exec(ctx, insert, "d1", now); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, insert, "d2", now); err == nil {
		t.Fatal("expected UNIQUE(tenant_id,kind,locale,version) to reject duplicate")
	}
}

func TestContentVersionPrimaryKey(t *testing.T) {
	pool, _ := newTestEnv(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO content_items (id,tenant_id,type,status,schedule,created_by)
		VALUES ('c1','t1','banner',1,'{"start_at":"2026-12-01T00:00:00Z"}'::jsonb,'ops1')`); err != nil {
		t.Fatal(err)
	}
	insert := `INSERT INTO content_versions (content_id,version,locale,payload,status)
		VALUES ('c1',1,'zh-CN','{"title":"首充"}'::jsonb,1)`
	if _, err := pool.Exec(ctx, insert); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, insert); err == nil {
		t.Fatal("expected PRIMARY KEY(content_id,version,locale) to reject duplicate")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO content_versions (content_id,version,locale,payload,status)
		VALUES ('c1',1,'en-US','{"title":"First deposit"}'::jsonb,1)`); err != nil {
		t.Fatalf("different locale must be allowed: %v", err)
	}
}

func TestMigrationCreatesAllTables(t *testing.T) {
	pool, schema := newTestEnv(t)
	ctx := context.Background()
	want := []string{
		"content_items",
		"content_versions",
		"placements",
		"media_assets",
		"legal_documents",
		"legal_consents",
		"content_impressions",
		"content_snooze",
	}
	for _, table := range want {
		var exists bool
		err := pool.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM information_schema.tables
			 WHERE table_schema = $1 AND table_name = $2)`, schema, table).Scan(&exists)
		if err != nil {
			t.Fatal(err)
		}
		if !exists {
			t.Fatalf("table %s missing after migration", table)
		}
	}
}
