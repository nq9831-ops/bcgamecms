package export

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The three methods below are the only production writers for the job states
// between "requested" and "expired". Downstream windows (admin approval wiring,
// cmd/scheduler) code against these signatures; nothing outside this file may
// UPDATE export_jobs.status directly.

// Approve records the approval centre's decision for a pending job:
// JobPending → JobApproved, stamping approved_at. Replaying it on an already
// approved job is a no-op that leaves approved_at untouched, so a retried
// callback stays safe. A job in any other state answers EXP_STATE_INVALID (409)
// and an id the tenant does not own answers EXP_NOT_FOUND (404). The caller
// owns the "was it actually approved" question: Approve is the write-side mirror
// of approval.Act's success, not a substitute for it.
func (s *Store) Approve(ctx context.Context, tenantID, jobID string) error {
	return s.decide(ctx, tenantID, jobID, JobApproved)
}

// Reject records the approval centre's refusal: JobPending → JobRejected.
// Replaying it is a no-op; any other live state answers EXP_STATE_INVALID.
func (s *Store) Reject(ctx context.Context, tenantID, jobID string) error {
	return s.decide(ctx, tenantID, jobID, JobRejected)
}

func (s *Store) decide(ctx context.Context, tenantID, jobID string, to Status) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var current Status
	err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT status FROM %s WHERE id=$1 AND tenant_id=$2 FOR UPDATE`, s.tables.jobs),
		jobID, tenantID).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return &Violation{Code: "EXP_NOT_FOUND", HTTPStatus: 404}
	}
	if err != nil {
		return err
	}
	if current == to {
		return tx.Commit(ctx)
	}
	if current != JobPending {
		return &Violation{Code: "EXP_STATE_INVALID", HTTPStatus: 409, Detail: fmt.Sprintf("job status %d is not pending", current)}
	}
	set := "status=$1"
	if to == JobApproved {
		set += ", approved_at=now()"
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET %s WHERE id=$2 AND tenant_id=$3 AND status=$4`, s.tables.jobs, set),
		to, jobID, tenantID, JobPending); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ExpireStale closes the last open door in the lifecycle: a job that was approved
// but never rendered (or whose render died mid-flight) would otherwise stay
// exportable forever. It sweeps JobApproved/JobRendering rows with no file to
// JobExpired once they pass their window, and returns how many rows it expired.
//
// Window rule (the brief defines expiry only for the 24h one-time download link,
// so the same configurable horizon is reused for the approval window): a job is
// stale when COALESCE(approved_at, created_at) is older than now minus
// Config.LinkTTL. `now` is passed in rather than read from the clock so a
// scheduler run is reproducible and testable.
//
// This is a system sweep and deliberately carries no tenant filter, matching
// approval.EscalateDue; it is idempotent because the guarded UPDATE only matches
// the two expirable statuses, so a second pass finds nothing. Jobs that were
// never approved stay pending for the approval centre to escalate, and rendered
// jobs (JobReady/JobConsumed) expire through their download token instead.
//
// The FOR UPDATE SKIP LOCKED read runs on the pool, so its row locks are
// statement-scoped; the guarded UPDATE plus the RowsAffected check are what keep
// two concurrent sweeps from double-counting a row.
func (s *Store) ExpireStale(ctx context.Context, now time.Time) (int, error) {
	deadline := now.UTC().Add(-s.cfg.LinkTTL)
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`SELECT id FROM %s
		WHERE status IN ($1,$2) AND file_id IS NULL AND COALESCE(approved_at, created_at) <= $3
		ORDER BY COALESCE(approved_at, created_at), id FOR UPDATE SKIP LOCKED`, s.tables.jobs),
		JobApproved, JobRendering, deadline)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	expired := 0
	for _, id := range ids {
		tag, err := s.pool.Exec(ctx, fmt.Sprintf(`UPDATE %s SET status=$1 WHERE id=$2 AND status IN ($3,$4) AND file_id IS NULL`,
			s.tables.jobs), JobExpired, id, JobApproved, JobRendering)
		if err != nil {
			return expired, err
		}
		if tag.RowsAffected() == 0 {
			continue
		}
		expired++
	}
	return expired, nil
}
