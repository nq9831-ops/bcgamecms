package migrate

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

const defaultSmokeDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"

// setupSmoke connects to the real test database and gives this process its own
// schema (and its own domain/ledger namespace) so concurrent test runs cannot
// collide. Cleanup drops the schema and removes only our ledger rows.
func setupSmoke(t *testing.T) (*pgxpool.Pool, string, string) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = defaultSmokeDSN
	}
	schema := fmt.Sprintf("w25_migrate_%d", os.Getpid())
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("postgres configuration: %v", err)
	}
	config.ConnConfig.RuntimeParams["search_path"] = schema
	ctx := context.Background()
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("postgres unavailable: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatalf("postgres unreachable: %v", err)
	}
	cleanup := func() {
		ctx := context.Background()
		if _, err := pool.Exec(ctx, "DELETE FROM "+RecordTable+" WHERE domain = $1", schema); err != nil {
			// The table may not exist if a test never applied anything.
			if !strings.Contains(err.Error(), "does not exist") {
				t.Errorf("delete ledger rows: %v", err)
			}
		}
		if _, err := pool.Exec(ctx, fmt.Sprintf("DROP SCHEMA IF EXISTS %s CASCADE", schema)); err != nil {
			t.Errorf("drop schema: %v", err)
		}
		pool.Close()
	}
	t.Cleanup(cleanup)
	if _, err := pool.Exec(ctx, fmt.Sprintf("DROP SCHEMA IF EXISTS %s CASCADE", schema)); err != nil {
		cleanup()
		t.Fatalf("drop schema: %v", err)
	}
	if _, err := pool.Exec(ctx, fmt.Sprintf("CREATE SCHEMA %s", schema)); err != nil {
		cleanup()
		t.Fatalf("create schema: %v", err)
	}
	return pool, schema, dsn
}

func countRecords(t *testing.T, pool *pgxpool.Pool, domain string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM "+RecordTable+" WHERE domain = $1", domain).Scan(&count); err != nil {
		t.Fatalf("count records: %v", err)
	}
	return count
}

// copyAuthMigrations builds <dir>/<domain>/migrations/ from the real
// db/auth/migrations tree. The domain is the isolated schema name, so the
// default "SET LOCAL search_path = <domain>" path is exercised unchanged.
func copyAuthMigrations(t *testing.T, domain string) (string, []string, []Domain) {
	t.Helper()
	dir := t.TempDir()
	target := filepath.Join(dir, domain, "migrations")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	paths, err := filepath.Glob(filepath.Join("..", "..", "db", "auth", "migrations", "*.sql"))
	if err != nil {
		t.Fatalf("glob auth migrations: %v", err)
	}
	sort.Strings(paths)
	if len(paths) == 0 {
		t.Fatal("no auth migrations found")
	}
	var names []string
	for _, path := range paths {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		name := filepath.Base(path)
		if err := os.WriteFile(filepath.Join(target, name), content, 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		names = append(names, name)
	}
	domains, err := Discover(dir)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	return dir, names, domains
}

func TestApplyAuthMigrationsSmoke(t *testing.T) {
	pool, schema, _ := setupSmoke(t)
	ctx := context.Background()
	dir, names, domains := copyAuthMigrations(t, schema)
	if len(domains) != 1 || domains[0].Name != schema || len(domains[0].Migrations) != len(names) {
		t.Fatalf("unexpected discovery: %+v", domains)
	}
	runner := &Runner{Pool: pool, Dir: dir, Schema: schema}

	report, err := runner.Run(ctx)
	if err != nil {
		t.Fatalf("first Apply: %v", err)
	}
	if len(report.Domains) != 1 || report.DryRun {
		t.Fatalf("unexpected report: %+v", report)
	}
	if got := report.Domains[0].Applied; !reflect.DeepEqual(got, names) {
		t.Fatalf("applied = %v, want %v", got, names)
	}
	if len(report.Domains[0].Skipped) != 0 {
		t.Fatalf("first run skipped files: %v", report.Domains[0].Skipped)
	}
	if got := countRecords(t, pool, schema); got != len(names) {
		t.Fatalf("ledger rows = %d, want %d", got, len(names))
	}
	// Ledger checksums must equal the sha256 of the real files.
	rows, err := pool.Query(ctx, "SELECT filename, checksum FROM "+RecordTable+" WHERE domain = $1 ORDER BY filename", schema)
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	defer rows.Close()
	checksums := make(map[string]string)
	for rows.Next() {
		var name, checksum string
		if err := rows.Scan(&name, &checksum); err != nil {
			t.Fatalf("scan ledger: %v", err)
		}
		checksums[name] = checksum
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate ledger: %v", err)
	}
	for _, migration := range domains[0].Migrations {
		if checksums[migration.Filename] != migration.Checksum {
			t.Fatalf("ledger checksum for %s = %q, want %q", migration.Filename, checksums[migration.Filename], migration.Checksum)
		}
	}
	// The auth tables really landed in our isolated schema.
	var usersExists bool
	if err := pool.QueryRow(ctx, fmt.Sprintf("SELECT to_regclass('%s.users') IS NOT NULL", schema)).Scan(&usersExists); err != nil {
		t.Fatalf("check users table: %v", err)
	}
	if !usersExists {
		t.Fatal("auth users table was not created in the isolated schema")
	}

	// Second Apply is fully idempotent.
	report, err = runner.Run(ctx)
	if err != nil {
		t.Fatalf("second Apply: %v", err)
	}
	if len(report.Domains[0].Applied) != 0 || !reflect.DeepEqual(report.Domains[0].Skipped, names) {
		t.Fatalf("second run not fully skipped: %+v", report.Domains[0])
	}
	if got := countRecords(t, pool, schema); got != len(names) {
		t.Fatalf("ledger rows after second run = %d, want %d", got, len(names))
	}

	// Dry-run with pending files: remove our ledger rows so there is something
	// to preview, then assert nothing is written and no migration SQL runs.
	if _, err := pool.Exec(ctx, "DELETE FROM "+RecordTable+" WHERE domain = $1", schema); err != nil {
		t.Fatalf("reset ledger: %v", err)
	}
	dry, err := (&Runner{Pool: pool, Dir: dir, Schema: schema, Only: []string{schema}, DryRun: true}).Run(ctx)
	if err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if !dry.DryRun || !reflect.DeepEqual(dry.Domains[0].WouldApply, names) || len(dry.Domains[0].Applied) != 0 {
		t.Fatalf("unexpected dry-run report: %+v", dry)
	}
	if got := countRecords(t, pool, schema); got != 0 {
		t.Fatalf("dry-run wrote %d ledger rows, want 0", got)
	}
	// 001_init.sql has no IF NOT EXISTS, so re-executing it would fail on the
	// existing users table; the successful dry-run proves no SQL was executed.
	var tables int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM information_schema.tables WHERE table_schema = $1 AND table_name = 'users'", schema).Scan(&tables); err != nil {
		t.Fatalf("check tables: %v", err)
	}
	if tables != 1 {
		t.Fatalf("users table count = %d, want 1", tables)
	}
}

func TestApplyRollsBackFailedFile(t *testing.T) {
	pool, schema, _ := setupSmoke(t)
	ctx := context.Background()
	dir := t.TempDir()
	writeDomain(t, dir, schema, map[string]string{
		"001_bad.sql": "BEGIN;\nCREATE TABLE should_not_exist (i int);\nSELECT 1/0;\nCOMMIT;\n",
	})
	_, err := (&Runner{Pool: pool, Dir: dir, Schema: schema}).Run(ctx)
	if err == nil {
		t.Fatal("expected failure from broken migration")
	}
	if !strings.Contains(err.Error(), schema+"/001_bad.sql") {
		t.Fatalf("error lacks domain/filename context: %v", err)
	}
	var exists bool
	if err := pool.QueryRow(ctx, fmt.Sprintf("SELECT to_regclass('%s.should_not_exist') IS NOT NULL", schema)).Scan(&exists); err != nil {
		t.Fatalf("check rolled-back table: %v", err)
	}
	if exists {
		t.Fatal("failed migration left a table behind (transaction was not rolled back)")
	}
	if got := countRecords(t, pool, schema); got != 0 {
		t.Fatalf("failed migration wrote %d ledger rows, want 0", got)
	}
}
