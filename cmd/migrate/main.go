// Command migrate is the repository's unified, idempotent database migration
// CLI. It applies <dir>/<domain>/migrations/NNN_*.sql in domain and filename
// order, one transaction per file, and records each success in
// public.bcgame_schema_migrations.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"

	"bcgame/internal/migrate"

	"github.com/jackc/pgx/v5/pgxpool"
)

const defaultDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"

const helpText = `migrate — idempotent per-domain SQL migration runner (module bcgame).

Usage:
  go run ./cmd/migrate [flags]
  migrate --dsn "$DSN" --dir db --only auth,ledger
  migrate --dry-run --only auth

Flags (also printed by --help below):
  --dsn       PostgreSQL DSN. Precedence: --dsn > MIGRATE_DATABASE_URL >
              DATABASE_URL > built-in default (local test database).
  --dir       Root containing <domain>/migrations/*.sql (default "db").
  --only      Comma-separated domain names; unknown names are errors.
              Empty means every domain found under --dir.
  --dry-run   Read-only: list files that would run. Does NOT create schemas,
              does NOT create public.bcgame_schema_migrations, does NOT write
              records and does NOT execute any migration SQL.

Behavior / notes:
  * Filenames must match ^\d{3}_[a-z0-9_]+\.sql$; duplicate numeric prefixes
    inside one domain are rejected. Domains and files run in name order.
  * Domain names are whitelisted (^[a-z][a-z0-9_]*$) before being used as SQL
    identifiers. Each file's transaction does
    SET LOCAL search_path = "<domain>" (schema created if missing), runs the SQL,
    then INSERTs its sha256 record into public.bcgame_schema_migrations; the
    whole file rolls back on error. Migration files must not name a schema.
  * Re-running is a no-op (already applied files are skipped). Changing an
    already applied file is a hard checksum-mismatch error; add a new NNN_*.sql
    instead. Applied files missing from --dir are also errors.
  * Every SQL file under --dir is a migration, including seed files such as
    db/lobby/migrations/002_seed_demo.sql. To skip seeds, point --dir at a
    prepared tree without them, or use --only to exclude the lobby domain.
  * --dsn credentials are never logged; only host:port/database is shown.
  * --schema overrides the target schema for the run and requires exactly one
    --only domain (so domains can never be mixed into one schema). Use it when
    a deployment maps a domain to a non-default schema, e.g.
    migrate --dsn "$DSN" --only ledger --schema public
  * For deployments with one DSN per domain (e.g. <DOMAIN>_DATABASE_URL), run
    this command once per DSN with the matching --only <domain>; the shared
    ledger lives in public of whichever database each DSN points at.

`

// resolveDSN applies the documented precedence without ever returning the DSN
// to the logger.
func resolveDSN(flagValue string, getenv func(string) string) string {
	for _, candidate := range []string{flagValue, getenv("MIGRATE_DATABASE_URL"), getenv("DATABASE_URL")} {
		if candidate != "" {
			return candidate
		}
	}
	return defaultDSN
}

// parseOnly splits a comma-separated --only value; invalid identifiers are
// rejected here (unknown-but-valid names are rejected by migrate.Plan).
func parseOnly(value string) ([]string, error) {
	var only []string
	seen := make(map[string]bool)
	for _, part := range strings.Split(value, ",") {
		name := strings.TrimSpace(part)
		if name == "" {
			continue
		}
		if err := migrate.ValidateIdentifier(name); err != nil {
			return nil, fmt.Errorf("migrate: --only value: %w", err)
		}
		if !seen[name] {
			seen[name] = true
			only = append(only, name)
		}
	}
	return only, nil
}

// describeTarget prints only host:port/database, never credentials or the DSN.
func describeTarget(cfg *pgxpool.Config) string {
	return fmt.Sprintf("%s:%d/%s", cfg.ConnConfig.Host, cfg.ConnConfig.Port, cfg.ConnConfig.Database)
}

var keywordPasswordRE = regexp.MustCompile(`(?i)password\s*=\s*'?([^'\s]+)'?`)

// redact keeps a parse error's detail but strips the DSN and its password.
func redact(err error, dsn string) error {
	message := strings.ReplaceAll(err.Error(), dsn, "[dsn hidden]")
	if parsed, parseErr := url.Parse(dsn); parseErr == nil && parsed.User != nil {
		if password, ok := parsed.User.Password(); ok && password != "" {
			message = strings.ReplaceAll(message, password, "[password hidden]")
		}
	}
	if match := keywordPasswordRE.FindStringSubmatch(dsn); len(match) == 2 && match[1] != "" {
		message = strings.ReplaceAll(message, match[1], "[password hidden]")
	}
	return errors.New(message)
}

func printReport(out io.Writer, report *migrate.Report) {
	applied, skipped, wouldApply := 0, 0, 0
	for _, domain := range report.Domains {
		applied += len(domain.Applied)
		skipped += len(domain.Skipped)
		wouldApply += len(domain.WouldApply)
		if report.DryRun {
			fmt.Fprintf(out, "%s: would apply %d, already applied %d\n", domain.Domain, len(domain.WouldApply), len(domain.Skipped))
			for _, name := range domain.WouldApply {
				fmt.Fprintf(out, "  would apply %s\n", name)
			}
			continue
		}
		fmt.Fprintf(out, "%s: applied %d, skipped %d\n", domain.Domain, len(domain.Applied), len(domain.Skipped))
		for _, name := range domain.Applied {
			fmt.Fprintf(out, "  applied %s\n", name)
		}
	}
	if report.DryRun {
		fmt.Fprintf(out, "migrate: dry-run done (%d would apply, %d already applied across %d domains); no writes performed\n", wouldApply, skipped, len(report.Domains))
		return
	}
	fmt.Fprintf(out, "migrate: done (applied %d, skipped %d across %d domains)\n", applied, skipped, len(report.Domains))
}

func run(args []string, getenv func(string) string, out io.Writer) error {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	fs.SetOutput(out)
	dsnFlag := fs.String("dsn", "", "PostgreSQL DSN (default: $MIGRATE_DATABASE_URL, $DATABASE_URL, then local test DB)")
	dirFlag := fs.String("dir", "db", "root directory of <domain>/migrations/*.sql")
	onlyFlag := fs.String("only", "", "comma-separated domain names (default: all domains)")
	schemaFlag := fs.String("schema", "", "override target schema (requires exactly one --only domain)")
	dryRunFlag := fs.Bool("dry-run", false, "read-only preview, no schema/table/record/SQL writes")
	fs.Usage = func() {
		fmt.Fprint(out, helpText)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err // flag.ErrHelp prints usage itself
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("migrate: unexpected positional arguments: %s", strings.Join(fs.Args(), " "))
	}
	only, err := parseOnly(*onlyFlag)
	if err != nil {
		return err
	}
	schema := strings.TrimSpace(*schemaFlag)
	if schema != "" {
		if err := migrate.ValidateIdentifier(schema); err != nil {
			return fmt.Errorf("migrate: --schema value: %w", err)
		}
		if len(only) != 1 {
			return errors.New("migrate: --schema requires exactly one --only domain (domains must not share a schema)")
		}
	}
	if strings.TrimSpace(*dirFlag) == "" {
		return errors.New("migrate: --dir must not be empty")
	}
	dsn := resolveDSN(*dsnFlag, getenv)
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return fmt.Errorf("migrate: invalid --dsn: %w", redact(err, dsn))
	}
	ctx := context.Background()
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return fmt.Errorf("migrate: create pool: %w", redact(err, dsn))
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		return fmt.Errorf("migrate: database unreachable at %s: %w", describeTarget(config), redact(err, dsn))
	}
	fmt.Fprintf(out, "migrate: target %s (credentials hidden)\n", describeTarget(config))
	runner := &migrate.Runner{
		Pool:   pool,
		Dir:    *dirFlag,
		Only:   only,
		DryRun: *dryRunFlag,
		Schema: schema,
	}
	report, err := runner.Run(ctx)
	if err != nil {
		return err
	}
	printReport(out, report)
	return nil
}

func main() {
	if err := run(os.Args[1:], os.Getenv, os.Stdout); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
