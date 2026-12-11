package migrate

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeDomain(t *testing.T, dir, domain string, files map[string]string) {
	t.Helper()
	path := filepath.Join(dir, domain, "migrations")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(path, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
}

func domainNames(domains []Domain) []string {
	names := make([]string, 0, len(domains))
	for _, domain := range domains {
		names = append(names, domain.Name)
	}
	return names
}

func TestDiscoverOrdersDomainsAndFiles(t *testing.T) {
	dir := t.TempDir()
	writeDomain(t, dir, "zeta", map[string]string{
		"010_last.sql":  "SELECT 10;",
		"001_init.sql":  "SELECT 1;",
		"002_index.sql": "SELECT 2;",
	})
	writeDomain(t, dir, "alpha", map[string]string{
		"001_init.sql": "CREATE TABLE t (i int);",
	})
	// A directory without a migrations/ subdir is not a domain.
	if err := os.MkdirAll(filepath.Join(dir, "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	domains, err := Discover(dir)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if got, want := domainNames(domains), []string{"alpha", "zeta"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("domain order = %v, want %v", got, want)
	}
	if got, want := filenames(domains[1].Migrations), []string{"001_init.sql", "002_index.sql", "010_last.sql"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("file order = %v, want %v", got, want)
	}
	if got, want := []int{domains[1].Migrations[0].Number, domains[1].Migrations[2].Number}, []int{1, 10}; !reflect.DeepEqual(got, want) {
		t.Fatalf("numbers = %v, want %v", got, want)
	}
	for _, migration := range domains[1].Migrations {
		content, err := os.ReadFile(migration.Path)
		if err != nil {
			t.Fatal(err)
		}
		if migration.Checksum != Checksum(content) {
			t.Fatalf("checksum for %s not sha256 of file content", migration.Filename)
		}
		if migration.SQL != string(content) {
			t.Fatalf("SQL for %s differs from file content", migration.Filename)
		}
		if migration.Domain != "zeta" {
			t.Fatalf("domain = %q, want zeta", migration.Domain)
		}
	}
}

func TestDiscoverRejectsInvalidFilenames(t *testing.T) {
	for _, name := range []string{
		"1_init.sql", "0001_init.sql", "001_Init.sql", "001-init.sql",
		"001_.sql", "001_init.SQL", "init.sql", "001_a b.sql",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeDomain(t, dir, "auth", map[string]string{name: "SELECT 1;"})
			if _, err := Discover(dir); err == nil {
				t.Fatalf("expected error for %q", name)
			} else if !strings.Contains(err.Error(), "invalid migration filename") {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestDiscoverIgnoresNonSQLFiles(t *testing.T) {
	dir := t.TempDir()
	writeDomain(t, dir, "auth", map[string]string{
		"001_init.sql":     "SELECT 1;",
		"001_init.sql.bak": "SELECT 0;",
		"README.md":        "notes",
	})
	domains, err := Discover(dir)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if got := filenames(domains[0].Migrations); !reflect.DeepEqual(got, []string{"001_init.sql"}) {
		t.Fatalf("migrations = %v, want only 001_init.sql", got)
	}
}

func TestDiscoverSelectedScopesValidation(t *testing.T) {
	dir := t.TempDir()
	writeDomain(t, dir, "alpha", map[string]string{"001_init.sql": "SELECT 1;"})
	writeDomain(t, dir, "beta", map[string]string{
		"006_a.sql": "SELECT 1;",
		"006_b.sql": "SELECT 2;", // malformed, unrelated domain
	})
	if _, err := Discover(dir); err == nil {
		t.Fatal("full Discover should reject beta's duplicate number")
	}
	domains, err := DiscoverSelected(dir, []string{"alpha"})
	if err != nil {
		t.Fatalf("DiscoverSelected: %v", err)
	}
	if got := domainNames(domains); !reflect.DeepEqual(got, []string{"alpha"}) {
		t.Fatalf("selected domains = %v", got)
	}
	if _, err := DiscoverSelected(dir, []string{"alpha", "ghost"}); err == nil || !strings.Contains(err.Error(), "unknown domain") {
		t.Fatalf("unknown domain error = %v", err)
	}
	if _, err := DiscoverSelected(dir, []string{"beta"}); err == nil || !strings.Contains(err.Error(), "duplicate migration number") {
		t.Fatalf("selected duplicate error = %v", err)
	}
}

func TestRunnerOnlyScopesBrokenDomains(t *testing.T) {
	dir := t.TempDir()
	writeDomain(t, dir, "auth", map[string]string{"001_init.sql": "SELECT 1;"})
	writeDomain(t, dir, "broken", map[string]string{"bad-name.sql": "SELECT 1;"})
	report, err := (&Runner{Dir: dir, Only: []string{"auth"}, DryRun: true}).Run(context.Background())
	if err != nil {
		t.Fatalf("targeted dry-run: %v", err)
	}
	if len(report.Domains) != 1 || !reflect.DeepEqual(report.Domains[0].WouldApply, []string{"001_init.sql"}) {
		t.Fatalf("unexpected report: %+v", report)
	}
	if _, err := (&Runner{Dir: dir, Only: []string{"ghost"}, DryRun: true}).Run(context.Background()); err == nil || !strings.Contains(err.Error(), "unknown domain") {
		t.Fatalf("unknown --only error = %v", err)
	}
}

func TestDiscoverRejectsDuplicateNumber(t *testing.T) {
	dir := t.TempDir()
	writeDomain(t, dir, "withdraw", map[string]string{
		"006_withdrawal_method_id.sql": "SELECT 1;",
		"006_recon_indexes.sql":        "SELECT 2;",
	})
	_, err := Discover(dir)
	if err == nil {
		t.Fatal("expected duplicate number error")
	}
	if !strings.Contains(err.Error(), "duplicate migration number 006") || !strings.Contains(err.Error(), "withdraw") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDiscoverEmptyAndMissingDir(t *testing.T) {
	dir := t.TempDir()
	domains, err := Discover(dir)
	if err != nil {
		t.Fatalf("empty dir: %v", err)
	}
	if len(domains) != 0 {
		t.Fatalf("empty dir returned %v", domainNames(domains))
	}
	writeDomain(t, dir, "empty_domain", nil)
	domains, err = Discover(dir)
	if err != nil {
		t.Fatalf("domain without files: %v", err)
	}
	if len(domains) != 1 || len(domains[0].Migrations) != 0 {
		t.Fatalf("expected one empty domain, got %+v", domains)
	}
	if _, err := Discover(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("expected error for missing dir")
	}
	if _, err := Discover(""); err == nil {
		t.Fatal("expected error for empty --dir")
	}
}

func TestDiscoverRejectsInvalidDomainName(t *testing.T) {
	for _, name := range []string{"Bad-Domain", "9domain", "auth;drop", "Auth", ""} {
		if name == "" {
			continue
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeDomain(t, dir, name, map[string]string{"001_init.sql": "SELECT 1;"})
			if _, err := Discover(dir); err == nil {
				t.Fatalf("expected error for domain %q", name)
			} else if !strings.Contains(err.Error(), "invalid identifier") {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestValidateIdentifier(t *testing.T) {
	for _, name := range []string{"auth", "a", "game_2", "w25_migrate_123"} {
		if err := ValidateIdentifier(name); err != nil {
			t.Errorf("%q should be valid: %v", name, err)
		}
	}
	for _, name := range []string{"", "Auth", "1auth", `auth"; DROP SCHEMA public; --`, "auth-x", "_auth"} {
		if err := ValidateIdentifier(name); err == nil {
			t.Errorf("%q should be rejected", name)
		}
	}
}

func TestPlanFilterAndIdempotency(t *testing.T) {
	dir := t.TempDir()
	writeDomain(t, dir, "alpha", map[string]string{
		"001_init.sql": "SELECT 1;",
		"002_more.sql": "SELECT 2;",
	})
	writeDomain(t, dir, "beta", map[string]string{"001_init.sql": "SELECT 3;"})
	domains, err := Discover(dir)
	if err != nil {
		t.Fatal(err)
	}
	alpha001 := domains[0].Migrations[0]
	beta001 := domains[1].Migrations[0]

	plan, err := Plan(domains, []Record{{Domain: "alpha", Filename: "001_init.sql", Checksum: alpha001.Checksum}}, nil)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plan.Domains) != 2 {
		t.Fatalf("expected 2 domains, got %d", len(plan.Domains))
	}
	if got, want := filenames(plan.Domains[0].Pending), []string{"002_more.sql"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("alpha pending = %v, want %v", got, want)
	}
	if got, want := filenames(plan.Domains[0].Applied), []string{"001_init.sql"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("alpha applied = %v, want %v", got, want)
	}
	if got, want := filenames(plan.Domains[1].Pending), []string{"001_init.sql"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("beta pending = %v, want %v", got, want)
	}

	plan, err = Plan(domains, nil, []string{"beta"})
	if err != nil {
		t.Fatalf("Plan with --only: %v", err)
	}
	if len(plan.Domains) != 1 || plan.Domains[0].Domain != "beta" {
		t.Fatalf("--only beta = %+v", plan.Domains)
	}

	if _, err := Plan(domains, nil, []string{"ghost"}); err == nil || !strings.Contains(err.Error(), "unknown domain") {
		t.Fatalf("unknown domain error = %v", err)
	}
	if _, err := Plan(domains, nil, []string{"Alpha"}); err == nil || !strings.Contains(err.Error(), "invalid identifier") {
		t.Fatalf("invalid --only error = %v", err)
	}

	all := []Record{
		{Domain: "alpha", Filename: "001_init.sql", Checksum: alpha001.Checksum},
		{Domain: "alpha", Filename: "002_more.sql", Checksum: domains[0].Migrations[1].Checksum},
		{Domain: "beta", Filename: "001_init.sql", Checksum: beta001.Checksum},
	}
	plan, err = Plan(domains, all, nil)
	if err != nil {
		t.Fatalf("idempotent Plan: %v", err)
	}
	for _, domain := range plan.Domains {
		if len(domain.Pending) != 0 {
			t.Fatalf("%s still pending after full application: %v", domain.Domain, filenames(domain.Pending))
		}
	}
}

func TestPlanChecksumTampering(t *testing.T) {
	dir := t.TempDir()
	writeDomain(t, dir, "auth", map[string]string{"001_init.sql": "CREATE TABLE users (i int);"})
	domains, err := Discover(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Plan(domains, []Record{{Domain: "auth", Filename: "001_init.sql", Checksum: strings.Repeat("a", 64)}}, nil)
	if err == nil {
		t.Fatal("expected checksum mismatch error")
	}
	if !strings.Contains(err.Error(), "checksum mismatch") || !strings.Contains(err.Error(), "auth/001_init.sql") {
		t.Fatalf("unexpected error: %v", err)
	}

	// A tampered, not-yet-applied file is fine: checksum is computed from disk.
	plan, err := Plan(domains, nil, nil)
	if err != nil {
		t.Fatalf("fresh plan: %v", err)
	}
	if len(plan.Domains[0].Pending) != 1 {
		t.Fatal("expected one pending file")
	}
}

func TestPlanMissingAppliedFile(t *testing.T) {
	dir := t.TempDir()
	writeDomain(t, dir, "auth", map[string]string{"001_init.sql": "SELECT 1;"})
	domains, err := Discover(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Plan(domains, []Record{{Domain: "auth", Filename: "002_gone.sql", Checksum: "x"}}, nil)
	if err == nil || !strings.Contains(err.Error(), "missing from --dir") {
		t.Fatalf("missing file error = %v", err)
	}
}

func TestStripTransactionControlPreservesDollarQuotes(t *testing.T) {
	sql := strings.Join([]string{
		"BEGIN;",
		"CREATE TABLE t (i int);",
		"CREATE OR REPLACE FUNCTION f() RETURNS trigger AS $$",
		"BEGIN",
		"  RETURN NEW;",
		"END;",
		"$$ LANGUAGE plpgsql;",
		"COMMIT;",
	}, "\n")
	got := stripTransactionControl(sql)
	if strings.Contains(got, "\nBEGIN;\n") || strings.HasPrefix(got, "BEGIN;") || strings.Contains(got, "COMMIT;") {
		t.Fatalf("transaction wrapper not stripped:\n%s", got)
	}
	for _, want := range []string{"CREATE TABLE t (i int);", "$$", "\nBEGIN\n", "\nEND;\n", "$$ LANGUAGE plpgsql;"} {
		if !strings.Contains(got, want) {
			t.Fatalf("PL/pgSQL body damaged, missing %q:\n%s", want, got)
		}
	}
}

func TestDryRunWithoutPoolIsReadOnly(t *testing.T) {
	dir := t.TempDir()
	writeDomain(t, dir, "auth", map[string]string{
		"001_init.sql": "BEGIN;\nCREATE TABLE t (i int);\nCOMMIT;",
		"002_more.sql": "SELECT 2;",
	})
	report, err := (&Runner{Dir: dir, DryRun: true}).Run(context.Background())
	if err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if !report.DryRun || len(report.Domains) != 1 {
		t.Fatalf("unexpected report %+v", report)
	}
	if got, want := report.Domains[0].WouldApply, []string{"001_init.sql", "002_more.sql"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("would apply = %v, want %v", got, want)
	}
	if len(report.Domains[0].Applied) != 0 {
		t.Fatalf("dry-run reported applied files: %v", report.Domains[0].Applied)
	}
	// No files or directories were created by the dry-run.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("dry-run modified the tree: %v", entries)
	}
}
