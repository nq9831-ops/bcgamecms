// Package migrate discovers and applies the repository's per-domain SQL
// migrations through one idempotent, transactional entry point.
//
// Layout: <dir>/<domain>/migrations/NNN_*.sql. Migration files never name a
// schema; the per-transaction search_path decides where objects land. Applied
// files are tracked in public.bcgame_schema_migrations, so the second run is a
// no-op and modified historical files are refused.
package migrate

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var (
	// migrationNameRE is the only accepted migration filename shape.
	migrationNameRE = regexp.MustCompile(`^\d{3}_[a-z0-9_]+\.sql$`)
	// identifierRE is the whitelist for any identifier we concatenate into SQL.
	identifierRE = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

// Migration is one SQL file ready to be executed.
type Migration struct {
	Domain   string // domain directory name
	Filename string // basename, e.g. 001_init.sql
	Number   int    // numeric prefix, e.g. 1
	Path     string // absolute or relative path on disk
	Checksum string // sha256 of the raw file bytes, hex encoded
	SQL      string // raw file contents
}

// Domain is one domain directory with its migrations in execution order.
type Domain struct {
	Name       string
	Migrations []Migration
}

// ValidateIdentifier enforces the whitelist for identifiers that are
// concatenated into SQL (domain names, schema names, --only values). Callers
// must use it before building any statement; values from SQL users always go
// through query parameters instead.
func ValidateIdentifier(name string) error {
	if !identifierRE.MatchString(name) {
		return fmt.Errorf("invalid identifier %q: must match ^[a-z][a-z0-9_]*$", name)
	}
	return nil
}

// Checksum returns the hex encoded sha256 of the raw migration file bytes.
func Checksum(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// Discover scans <dir>/<domain>/migrations/*.sql. Domains are returned in
// alphabetical order and files in filename order (the three digit prefix makes
// lexicographic order equal to numeric order). Filename shape, domain names and
// duplicate numeric prefixes are validated.
func Discover(dir string) ([]Domain, error) {
	names, err := domainNamesIn(dir)
	if err != nil {
		return nil, err
	}
	domains := make([]Domain, 0, len(names))
	for _, name := range names {
		domain, err := discoverDomain(dir, name)
		if err != nil {
			return nil, err
		}
		domains = append(domains, domain)
	}
	return domains, nil
}

// DiscoverSelected scans only the domains named by --only. It still rejects
// unknown domains and validates everything inside the selected domains, but a
// malformed unrelated domain cannot block a targeted run (or a targeted
// dry-run). Results are in alphabetical order.
func DiscoverSelected(dir string, only []string) ([]Domain, error) {
	names, err := domainNamesIn(dir)
	if err != nil {
		return nil, err
	}
	known := make(map[string]bool, len(names))
	for _, name := range names {
		known[name] = true
	}
	selected := make([]string, 0, len(only))
	for _, name := range only {
		if err := ValidateIdentifier(name); err != nil {
			return nil, fmt.Errorf("migrate: --only value: %w", err)
		}
		if !known[name] {
			return nil, fmt.Errorf("migrate: unknown domain %q in --only (known domains: %s)", name, strings.Join(names, ", "))
		}
		selected = append(selected, name)
	}
	sort.Strings(selected)
	domains := make([]Domain, 0, len(selected))
	for _, name := range selected {
		domain, err := discoverDomain(dir, name)
		if err != nil {
			return nil, err
		}
		domains = append(domains, domain)
	}
	return domains, nil
}

// domainNamesIn lists valid domain directories (those with a migrations/
// subdir), alphabetically sorted. Invalid names are an error: they are later
// concatenated into SQL, so they must pass the whitelist.
func domainNamesIn(dir string) ([]string, error) {
	if dir == "" {
		return nil, fmt.Errorf("migrate: --dir must not be empty")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("migrate: read domains directory %q: %w", dir, err)
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		name := entry.Name()
		if err := ValidateIdentifier(name); err != nil {
			return nil, fmt.Errorf("migrate: domain directory %q: %w", name, err)
		}
		info, err := os.Stat(filepath.Join(dir, name, "migrations"))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("migrate: stat %q/migrations: %w", name, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("migrate: %s/migrations is not a directory", name)
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

func discoverDomain(dir, name string) (Domain, error) {
	if err := ValidateIdentifier(name); err != nil {
		return Domain{}, fmt.Errorf("migrate: domain %q: %w", name, err)
	}
	migrationDir := filepath.Join(dir, name, "migrations")
	files, err := os.ReadDir(migrationDir)
	if err != nil {
		return Domain{}, fmt.Errorf("migrate: read %q: %w", migrationDir, err)
	}
	migrations := make([]Migration, 0, len(files))
	seen := make(map[int]string, len(files))
	for _, file := range files {
		filename := file.Name()
		if file.IsDir() || !strings.EqualFold(filepath.Ext(filename), ".sql") {
			continue // only *.sql files are migrations
		}
		if !migrationNameRE.MatchString(filename) {
			return Domain{}, fmt.Errorf("migrate: invalid migration filename %q in domain %q: expected ^\\d{3}_[a-z0-9_]+\\.sql$", filename, name)
		}
		number, err := strconv.Atoi(filename[:3])
		if err != nil {
			return Domain{}, fmt.Errorf("migrate: parse number from %q: %w", filename, err)
		}
		if previous, ok := seen[number]; ok {
			return Domain{}, fmt.Errorf("migrate: duplicate migration number %03d in domain %q: %q and %q", number, name, previous, filename)
		}
		seen[number] = filename
		path := filepath.Join(migrationDir, filename)
		content, err := os.ReadFile(path)
		if err != nil {
			return Domain{}, fmt.Errorf("migrate: read %s/%s: %w", name, filename, err)
		}
		migrations = append(migrations, Migration{
			Domain:   name,
			Filename: filename,
			Number:   number,
			Path:     path,
			Checksum: Checksum(content),
			SQL:      string(content),
		})
	}
	// Three digit prefixes make filename order the numeric execution order.
	sort.Slice(migrations, func(i, j int) bool { return migrations[i].Filename < migrations[j].Filename })
	return Domain{Name: name, Migrations: migrations}, nil
}
