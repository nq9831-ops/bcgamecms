package auth

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	defaultKYCPendingTTL = 72 * time.Hour
	defaultKYCGCLimit    = 100
	maxKYCGCLimit        = 1000
)

// WithKYCExpiry returns a store copy with a custom pending-review lifetime.
// Non-positive values retain the safe 72-hour default.
func (s *Store) WithKYCExpiry(ttl time.Duration) *Store {
	configured := *s
	if ttl > 0 {
		configured.kycExpiry = ttl
	}
	return &configured
}

// ExpireKYC transitions at most limit overdue pending records to expired.
// Re-running the job is idempotent because only status=1 rows are selected.
func (s *Store) ExpireKYC(ctx context.Context, now time.Time, limit int) (int, error) {
	if now.IsZero() {
		now = time.Now()
		if s.now != nil {
			now = s.now()
		}
	}
	now = now.UTC()
	ttl := s.kycExpiry
	if ttl <= 0 {
		ttl = defaultKYCPendingTTL
	}
	limit = boundedKYCLimit(limit)
	tag, err := s.pool.Exec(ctx, `
		WITH overdue AS (
			SELECT id FROM `+s.table("kyc_records")+`
			WHERE status = 1 AND (expires_at <= $1 OR (expires_at IS NULL AND created_at <= $1 - ($4 * interval '1 second')))
			ORDER BY created_at, id
			FOR UPDATE SKIP LOCKED
			LIMIT $2
		)
		UPDATE `+s.table("kyc_records")+` AS record
		SET status = 4, reviewed_at = $3, expires_at = COALESCE(record.expires_at, $3)
		FROM overdue
		WHERE record.id = overdue.id`, now, limit, now, ttl.Seconds())
	if err != nil {
		return 0, fmt.Errorf("auth: expire kyc records: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// ExpireKYC exposes the maintenance operation through the account service.
func (s *Service) ExpireKYC(ctx context.Context, now time.Time, limit int) (int, error) {
	return s.store.ExpireKYC(ctx, now, limit)
}

// DeleteOrphanKYCFiles exposes the maintenance operation through the account service.
func (s *Service) DeleteOrphanKYCFiles(ctx context.Context, olderThan time.Time, limit int) (int, error) {
	return s.store.DeleteOrphanKYCFiles(ctx, olderThan, limit)
}

// DeleteOrphanKYCFiles removes old, unreferenced files exposed by a safe
// backend lister. It never enumerates directories itself and never removes a
// path still referenced by kyc_files, including inactive metadata rows.
func (s *Store) DeleteOrphanKYCFiles(ctx context.Context, olderThan time.Time, limit int) (int, error) {
	if s.fileStore == nil {
		return 0, ErrKYCFileNotConfigured
	}
	lister, ok := s.fileStore.(KYCFileLister)
	if !ok {
		return 0, ErrKYCFileListUnsupported
	}
	if olderThan.IsZero() {
		olderThan = time.Now().Add(-24 * time.Hour)
	}
	olderThan = olderThan.UTC()
	limit = boundedKYCLimit(limit)

	if err := s.acquireKYCOperation(ctx); err != nil {
		return 0, fmt.Errorf("auth: wait for kyc file operation: %w", err)
	}
	defer func() { s.fileOpGate <- struct{}{} }()

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("auth: begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, kycFileGCAdvisoryLock); err != nil {
		return 0, fmt.Errorf("auth: lock kyc file gc: %w", err)
	}
	files, err := lister.List(ctx)
	if err != nil {
		return 0, fmt.Errorf("auth: list kyc files: %w", err)
	}
	references, err := s.kycFileReferences(ctx, tx)
	if err != nil {
		return 0, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	deleted := 0
	attempts := 0
	var failures []error
	for _, file := range files {
		if attempts >= limit || ctx.Err() != nil {
			break
		}
		if file.ModTime.IsZero() || !file.ModTime.Before(olderThan) {
			continue
		}
		if _, _, _, err := parseKYCPath(file.Path); err != nil {
			continue
		}
		if _, exists := references[file.Path]; exists {
			continue
		}
		attempts++
		if err := s.fileStore.Delete(ctx, file.Path); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				failures = append(failures, fmt.Errorf("auth: delete orphan kyc file: %w", err))
			}
			continue
		}
		deleted++
	}
	if err := ctx.Err(); err != nil {
		failures = append(failures, err)
	}
	if err := tx.Commit(ctx); err != nil {
		failures = append(failures, fmt.Errorf("auth: commit kyc file gc: %w", err))
	}
	return deleted, errors.Join(failures...)
}

func (s *Store) kycFileReferences(ctx context.Context, tx pgx.Tx) (map[string]struct{}, error) {
	rows, err := tx.Query(ctx, `SELECT path FROM `+s.table("kyc_files"))
	if err != nil {
		return nil, fmt.Errorf("auth: list kyc file references: %w", err)
	}
	defer rows.Close()
	references := make(map[string]struct{})
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, fmt.Errorf("auth: scan kyc file reference: %w", err)
		}
		references[path] = struct{}{}
		if local, ok := s.fileStore.(interface {
			normalizeStoredPath(string) (string, error)
		}); ok {
			if normalized, err := local.normalizeStoredPath(path); err == nil {
				references[normalized] = struct{}{}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("auth: iterate kyc file references: %w", err)
	}
	return references, nil
}

func boundedKYCLimit(limit int) int {
	if limit <= 0 {
		return defaultKYCGCLimit
	}
	if limit > maxKYCGCLimit {
		return maxKYCGCLimit
	}
	return limit
}
