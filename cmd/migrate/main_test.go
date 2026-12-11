package main

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"strings"
	"testing"

	"bcgame/internal/migrate"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestResolveDSNPrecedence(t *testing.T) {
	env := map[string]string{
		"MIGRATE_DATABASE_URL": "postgres://u:p@from-migrate/db",
		"DATABASE_URL":         "postgres://u:p@from-database/db",
	}
	getenv := func(name string) string { return env[name] }
	cases := []struct{ flagValue, want string }{
		{"postgres://u:p@from-flag/db", "postgres://u:p@from-flag/db"},
		{"", "postgres://u:p@from-migrate/db"},
	}
	for _, tc := range cases {
		if got := resolveDSN(tc.flagValue, getenv); got != tc.want {
			t.Fatalf("resolveDSN(%q) = %q, want %q", tc.flagValue, got, tc.want)
		}
	}
	env["MIGRATE_DATABASE_URL"] = ""
	if got := resolveDSN("", getenv); got != "postgres://u:p@from-database/db" {
		t.Fatalf("DATABASE_URL fallback = %q", got)
	}
	env["DATABASE_URL"] = ""
	if got := resolveDSN("", getenv); got != defaultDSN {
		t.Fatalf("default fallback = %q", got)
	}
}

func TestParseOnly(t *testing.T) {
	got, err := parseOnly("auth, ledger ,auth,")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "auth,ledger" {
		t.Fatalf("parseOnly = %v", got)
	}
	if got, err := parseOnly("  "); err != nil || len(got) != 0 {
		t.Fatalf("empty --only = %v, %v", got, err)
	}
	for _, value := range []string{"Auth", "auth;drop", "1auth"} {
		if _, err := parseOnly(value); err == nil {
			t.Fatalf("expected error for %q", value)
		}
	}
}

func TestRedactNeverLeaksPassword(t *testing.T) {
	dsn := "postgres://user:supersecret@127.0.0.1:5432/db"
	err := redact(errors.New("cannot parse `"+dsn+"`: bad option supersecret"), dsn)
	if strings.Contains(err.Error(), "supersecret") || strings.Contains(err.Error(), dsn) {
		t.Fatalf("password leaked: %v", err)
	}
	keyword := "host=127.0.0.1 password=kwsecret dbname=db"
	if got := redact(errors.New("cannot parse "+keyword), keyword).Error(); strings.Contains(got, "kwsecret") {
		t.Fatalf("keyword password leaked: %s", got)
	}
}

func TestDescribeTargetHasNoCredentials(t *testing.T) {
	config, err := pgxpool.ParseConfig("postgres://user:supersecret@127.0.0.1:54329/bcgame_test?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	if got := describeTarget(config); got != "127.0.0.1:54329/bcgame_test" {
		t.Fatalf("describeTarget = %q", got)
	}
}

func TestPrintReportSummary(t *testing.T) {
	var buf bytes.Buffer
	printReport(&buf, &migrate.Report{Domains: []migrate.DomainReport{
		{Domain: "auth", Applied: []string{"001_init.sql"}, Skipped: []string{"002_more.sql"}},
		{Domain: "ledger", Applied: nil, Skipped: []string{"001_init.sql"}},
	}})
	want := []string{"auth: applied 1, skipped 1", "applied 001_init.sql", "ledger: applied 0, skipped 1", "migrate: done (applied 1, skipped 2 across 2 domains)"}
	for _, line := range want {
		if !strings.Contains(buf.String(), line) {
			t.Fatalf("missing %q in:\n%s", line, buf.String())
		}
	}
	var dry bytes.Buffer
	printReport(&dry, &migrate.Report{DryRun: true, Domains: []migrate.DomainReport{
		{Domain: "auth", WouldApply: []string{"001_init.sql"}},
	}})
	if !strings.Contains(dry.String(), "auth: would apply 1, already applied 0") || !strings.Contains(dry.String(), "no writes performed") {
		t.Fatalf("unexpected dry-run summary:\n%s", dry.String())
	}
}

func TestRunHelpAndValidation(t *testing.T) {
	var buf bytes.Buffer
	if err := run([]string{"--help"}, func(string) string { return "" }, &buf); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("--help error = %v", err)
	}
	for _, text := range []string{"--dry-run", "--only", "--schema", "MIGRATE_DATABASE_URL", "bcgame_schema_migrations", "002_seed_demo.sql", "credentials"} {
		if !strings.Contains(buf.String(), text) {
			t.Fatalf("help missing %q", text)
		}
	}
	if err := run([]string{"positional"}, func(string) string { return "" }, io.Discard); err == nil || !strings.Contains(err.Error(), "unexpected positional") {
		t.Fatalf("positional args error = %v", err)
	}
	if err := run([]string{"--only", "BAD-DOMAIN"}, func(string) string { return "" }, io.Discard); err == nil || !strings.Contains(err.Error(), "invalid identifier") {
		t.Fatalf("bad --only error = %v", err)
	}
	if err := run([]string{"--dir", ""}, func(string) string { return "" }, io.Discard); err == nil {
		t.Fatal("expected empty --dir error")
	}
	for _, args := range [][]string{
		{"--schema", "public"},
		{"--schema", "public", "--only", "auth,ledger"},
	} {
		if err := run(args, func(string) string { return "" }, io.Discard); err == nil || !strings.Contains(err.Error(), "exactly one --only domain") {
			t.Fatalf("--schema %v error = %v", args, err)
		}
	}
	if err := run([]string{"--schema", "Bad-Schema", "--only", "auth"}, func(string) string { return "" }, io.Discard); err == nil || !strings.Contains(err.Error(), "invalid identifier") {
		t.Fatalf("bad --schema error = %v", err)
	}
}
