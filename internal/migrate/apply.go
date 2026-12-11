package migrate

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// RecordTable is the shared, explicitly schema-qualified ledger of applied
// migrations. It lives in public because SET LOCAL search_path points at the
// domain schema for the duration of every migration transaction.
const RecordTable = "public.bcgame_schema_migrations"

const createTableSQL = `CREATE TABLE IF NOT EXISTS public.bcgame_schema_migrations (
  domain     text        NOT NULL,
  filename   text        NOT NULL,
  checksum   text        NOT NULL,
  applied_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (domain, filename)
)`

// DomainReport is the outcome for one domain.
type DomainReport struct {
	Domain     string
	Applied    []string // files executed in this run
	Skipped    []string // files already applied (checksum verified)
	WouldApply []string // files a dry-run would execute
}

// Report is the outcome of a whole run, in domain order.
type Report struct {
	DryRun  bool
	Domains []DomainReport
}

// Runner ties discovery, planning and application together.
// Schema optionally overrides the per-transaction search_path target for every
// domain (used by tests that need an isolated schema); by default it is the
// domain name itself.
type Runner struct {
	Pool   *pgxpool.Pool
	Dir    string
	Only   []string
	DryRun bool
	Schema string
}

// Run discovers migrations, reads the applied records (read-only), verifies
// checksums, then applies everything pending. A dry-run stops right after
// planning: no table creation, no record writes, no migration SQL.
func (r *Runner) Run(ctx context.Context) (*Report, error) {
	if r.Schema != "" {
		if err := ValidateIdentifier(r.Schema); err != nil {
			return nil, fmt.Errorf("migrate: schema override: %w", err)
		}
	}
	var domains []Domain
	var err error
	if len(r.Only) > 0 {
		domains, err = DiscoverSelected(r.Dir, r.Only)
	} else {
		domains, err = Discover(r.Dir)
	}
	if err != nil {
		return nil, err
	}
	if r.Pool == nil && !r.DryRun {
		return nil, errors.New("migrate: database pool is required to apply migrations")
	}
	var applied []Record
	if r.Pool != nil {
		applied, err = LoadApplied(ctx, r.Pool)
		if err != nil {
			return nil, err
		}
	}
	plan, err := Plan(domains, applied, r.Only)
	if err != nil {
		return nil, err
	}
	if r.DryRun {
		report := &Report{DryRun: true}
		for _, domain := range plan.Domains {
			report.Domains = append(report.Domains, DomainReport{
				Domain:     domain.Domain,
				Skipped:    filenames(domain.Applied),
				WouldApply: filenames(domain.Pending),
			})
		}
		return report, nil
	}
	return Apply(ctx, r.Pool, plan, r.Schema)
}

// LoadApplied reads the ledger. It never creates the table and returns an empty
// slice when the ledger does not exist yet, so dry-runs stay strictly read-only.
func LoadApplied(ctx context.Context, pool *pgxpool.Pool) ([]Record, error) {
	if pool == nil {
		return nil, nil
	}
	var exists bool
	if err := pool.QueryRow(ctx, "SELECT to_regclass('"+RecordTable+"') IS NOT NULL").Scan(&exists); err != nil {
		return nil, fmt.Errorf("migrate: check %s: %w", RecordTable, err)
	}
	if !exists {
		return nil, nil
	}
	rows, err := pool.Query(ctx, "SELECT domain, filename, checksum, applied_at FROM "+RecordTable+" ORDER BY domain, filename")
	if err != nil {
		return nil, fmt.Errorf("migrate: read %s: %w", RecordTable, err)
	}
	defer rows.Close()
	var records []Record
	for rows.Next() {
		var record Record
		if err := rows.Scan(&record.Domain, &record.Filename, &record.Checksum, &record.AppliedAt); err != nil {
			return nil, fmt.Errorf("migrate: scan %s: %w", RecordTable, err)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("migrate: iterate %s: %w", RecordTable, err)
	}
	return records, nil
}

// Apply executes every pending file of the plan. Each file gets its own
// transaction: SET LOCAL search_path, the migration SQL, and the ledger INSERT
// commit or roll back together. schemaOverride, when set, is used for every
// domain instead of the domain name (test isolation).
func Apply(ctx context.Context, pool *pgxpool.Pool, plan *PlanResult, schemaOverride string) (*Report, error) {
	if pool == nil {
		return nil, errors.New("migrate: database pool is required to apply migrations")
	}
	if plan == nil {
		return nil, errors.New("migrate: nil plan")
	}
	if schemaOverride != "" {
		if err := ValidateIdentifier(schemaOverride); err != nil {
			return nil, fmt.Errorf("migrate: schema override: %w", err)
		}
	}
	if _, err := pool.Exec(ctx, createTableSQL); err != nil {
		return nil, fmt.Errorf("migrate: create %s: %w", RecordTable, err)
	}
	report := &Report{}
	for _, domain := range plan.Domains {
		schema := domain.Domain
		if schemaOverride != "" {
			schema = schemaOverride
		}
		if err := ValidateIdentifier(schema); err != nil {
			return nil, fmt.Errorf("migrate: domain %q: %w", domain.Domain, err)
		}
		entry := DomainReport{Domain: domain.Domain, Skipped: filenames(domain.Applied)}
		for _, migration := range domain.Pending {
			if err := applyOne(ctx, pool, schema, migration); err != nil {
				return report, err
			}
			entry.Applied = append(entry.Applied, migration.Filename)
		}
		report.Domains = append(report.Domains, entry)
	}
	return report, nil
}

// applyOne runs a single file transactionally. All statements referencing the
// ledger are explicitly public-qualified because SET LOCAL search_path hides
// public. The schema identifier is whitelist-validated and quoted; file names,
// domains and checksums go through query parameters.
func applyOne(ctx context.Context, pool *pgxpool.Pool, schema string, migration Migration) error {
	label := fmt.Sprintf("%s/%s", migration.Domain, migration.Filename)
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("migrate: begin transaction for %s: %w", label, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	quoted := `"` + schema + `"`
	if _, err := tx.Exec(ctx, "SET LOCAL search_path = "+quoted); err != nil {
		return fmt.Errorf("migrate: set search_path for %s: %w", label, err)
	}
	if _, err := tx.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS "+quoted); err != nil {
		return fmt.Errorf("migrate: create schema for %s: %w", label, err)
	}
	if _, err := tx.Exec(ctx, stripTransactionControl(migration.SQL)); err != nil {
		return fmt.Errorf("migrate: execute %s: %w", label, err)
	}
	if _, err := tx.Exec(ctx,
		"INSERT INTO "+RecordTable+" (domain, filename, checksum, applied_at) VALUES ($1, $2, $3, now())",
		migration.Domain, migration.Filename, migration.Checksum,
	); err != nil {
		return fmt.Errorf("migrate: record %s: %w", label, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("migrate: commit %s: %w", label, err)
	}
	return nil
}

var (
	txControlRE = regexp.MustCompile(`(?i)^\s*(BEGIN|COMMIT|ROLLBACK|START TRANSACTION|END)\s*;\s*$`)
	dollarTagRE = regexp.MustCompile(`\$\$|\$[A-Za-z_][A-Za-z0-9_]*\$`)
)

// stripTransactionControl removes the file's own BEGIN;/COMMIT; wrapper so the
// file really runs inside our transaction (an embedded COMMIT would otherwise
// commit early and break atomicity and SET LOCAL). Dollar-quoted PL/pgSQL bodies
// are left untouched: their BEGIN/END keywords are not transaction commands.
func stripTransactionControl(sql string) string {
	lines := strings.Split(sql, "\n")
	out := make([]string, 0, len(lines))
	tag := ""
	for _, line := range lines {
		inside := tag != ""
		if tag != "" {
			if strings.Contains(line, tag) {
				tag = ""
			}
		} else if matches := dollarTagRE.FindAllString(line, -1); len(matches)%2 == 1 {
			tag = matches[0]
			inside = true
		} else if len(matches) > 0 {
			inside = true
		}
		if !inside && txControlRE.MatchString(line) {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}
