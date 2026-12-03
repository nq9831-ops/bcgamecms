package support

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func setupCSSchema(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
	}
	const schema = "w0_cs"
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		pool.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
		pool.Close()
	})
	for _, path := range []string{
		"../../db/support/migrations/001_tickets.sql",
		"../../db/support/migrations/002_cs_schema.sql",
	} {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", path, err)
		}
	}
	return pool
}

func TestTicketsStatusExtendedToSeven(t *testing.T) {
	pool := setupCSSchema(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO tickets
		(id,ticket_no,tenant_id,user_id,type,status,priority,subject,description)
		VALUES ('t1','NO1','t1','u1','deposit',7,1,'主题','描述')`); err != nil {
		t.Fatalf("status 7 must be allowed after extension: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO tickets
		(id,ticket_no,tenant_id,user_id,type,status,priority,subject,description)
		VALUES ('t2','NO2','t1','u1','deposit',8,1,'主题','描述')`); err == nil {
		t.Fatal("status 8 must still be rejected")
	}
}

func TestTicketsHasSLAAndAssignmentColumns(t *testing.T) {
	pool := setupCSSchema(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO tickets
		(id,ticket_no,tenant_id,user_id,type,status,priority,subject,description,
		 assignee_id,skill_group,related_type,related_id,satisfaction)
		VALUES ('t1','NO1','t1','u1','withdrawal',2,1,'主题','描述','agent1','fund','withdrawal','w1',5)`); err != nil {
		t.Fatalf("extended columns missing: %v", err)
	}
}

func TestSupportMessageSeqIsMonotonic(t *testing.T) {
	pool := setupCSSchema(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO support_sessions (id,tenant_id,user_id,channel,status)
		VALUES ('s1','t1','u1','h5',1)`); err != nil {
		t.Fatal(err)
	}
	var first, second int64
	if err := pool.QueryRow(ctx, `INSERT INTO support_messages (tenant_id,session_id,sender_type,content_type,content)
		VALUES ('t1','s1',1,'text','你好') RETURNING id`).Scan(&first); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO support_messages (tenant_id,session_id,sender_type,content_type,content)
		VALUES ('t1','s1',2,'text','您好') RETURNING id`).Scan(&second); err != nil {
		t.Fatal(err)
	}
	if second <= first {
		t.Fatalf("seq must increase: %d then %d", first, second)
	}
}

func TestFAQSlugUniquePerTenant(t *testing.T) {
	pool := setupCSSchema(t)
	ctx := context.Background()
	insert := `INSERT INTO faq_articles (id,tenant_id,category,slug,title_i18n,body_i18n,status)
		VALUES ($1,'t1','deposit','how-to-deposit','{"zh-CN":"如何充值"}'::jsonb,'{"zh-CN":"正文"}'::jsonb,1)`
	if _, err := pool.Exec(ctx, insert, "f1"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, insert, "f2"); err == nil {
		t.Fatal("expected UNIQUE(tenant_id,slug) to reject duplicate")
	}
}
