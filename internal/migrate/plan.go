package migrate

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Record is one row of public.bcgame_schema_migrations.
type Record struct {
	Domain    string
	Filename  string
	Checksum  string
	AppliedAt time.Time
}

// DomainPlan is the pending/applied split for a single domain.
type DomainPlan struct {
	Domain  string
	Pending []Migration // to execute, in filename order
	Applied []Migration // already applied and checksum-verified
}

// PlanResult is the ordered set of domains a run will consider.
type PlanResult struct {
	Domains []DomainPlan
}

// Plan builds the execution plan: it filters domains by only (empty means all),
// removes already applied files, and refuses modified historical migrations.
// Unknown --only values are errors; existing applied rows whose file vanished
// are errors too, so a truncated --dir cannot be mistaken for a fresh database.
func Plan(domains []Domain, applied []Record, only []string) (*PlanResult, error) {
	known := make(map[string]bool, len(domains))
	names := make([]string, 0, len(domains))
	for _, domain := range domains {
		known[domain.Name] = true
		names = append(names, domain.Name)
	}
	sort.Strings(names)

	filter := make(map[string]bool, len(only))
	for _, name := range only {
		if err := ValidateIdentifier(name); err != nil {
			return nil, fmt.Errorf("migrate: --only value: %w", err)
		}
		if !known[name] {
			return nil, fmt.Errorf("migrate: unknown domain %q in --only (known domains: %s)", name, strings.Join(names, ", "))
		}
		filter[name] = true
	}

	type key struct{ domain, filename string }
	checksums := make(map[key]string, len(applied))
	for _, record := range applied {
		checksums[key{record.Domain, record.Filename}] = record.Checksum
	}

	result := &PlanResult{}
	for _, domain := range domains {
		if len(filter) > 0 && !filter[domain.Name] {
			continue
		}
		plan := DomainPlan{Domain: domain.Name}
		present := make(map[string]bool, len(domain.Migrations))
		for _, migration := range domain.Migrations {
			present[migration.Filename] = true
			previous, ok := checksums[key{domain.Name, migration.Filename}]
			if !ok {
				plan.Pending = append(plan.Pending, migration)
				continue
			}
			if previous != migration.Checksum {
				return nil, fmt.Errorf(
					"migrate: checksum mismatch for %s/%s: applied with %s but file now has %s (historical migrations are immutable; restore the file or add a new NNN_*.sql)",
					domain.Name, migration.Filename, previous, migration.Checksum,
				)
			}
			plan.Applied = append(plan.Applied, migration)
		}
		for entry := range checksums {
			if entry.domain == domain.Name && !present[entry.filename] {
				return nil, fmt.Errorf("migrate: applied migration %s/%s is missing from --dir", entry.domain, entry.filename)
			}
		}
		result.Domains = append(result.Domains, plan)
	}
	return result, nil
}

func filenames(migrations []Migration) []string {
	names := make([]string, 0, len(migrations))
	for _, migration := range migrations {
		names = append(names, migration.Filename)
	}
	return names
}
