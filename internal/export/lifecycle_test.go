package export

import (
	"context"
	"errors"
	"testing"
	"time"
)

// pendingJob requests a job and returns its id; every lifecycle test starts from
// the same frozen entry point rather than raw INSERTs.
func pendingJob(t *testing.T, s *Store) Job {
	t.Helper()
	job, err := s.Request(context.Background(), "t1", "ops1", "对账", "bets", map[string]any{}, 10)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	return job
}

func statusOf(t *testing.T, s *Store, jobID string) Status {
	t.Helper()
	var st Status
	if err := s.pool.QueryRow(context.Background(),
		`SELECT status FROM export_jobs WHERE id=$1`, jobID).Scan(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestApprovePendingJob(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	job := pendingJob(t, s)
	if err := s.Approve(ctx, "t1", job.ID); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if got := statusOf(t, s, job.ID); got != JobApproved {
		t.Fatalf("status=%d want JobApproved(%d)", got, JobApproved)
	}
	var approvedAt *time.Time
	if err := s.pool.QueryRow(ctx, `SELECT approved_at FROM export_jobs WHERE id=$1`, job.ID).Scan(&approvedAt); err != nil {
		t.Fatal(err)
	}
	if approvedAt == nil || approvedAt.IsZero() {
		t.Fatal("approve must stamp approved_at")
	}
}

func TestApproveIsIdempotent(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	job := pendingJob(t, s)
	if err := s.Approve(ctx, "t1", job.ID); err != nil {
		t.Fatal(err)
	}
	var first *time.Time
	if err := s.pool.QueryRow(ctx, `SELECT approved_at FROM export_jobs WHERE id=$1`, job.ID).Scan(&first); err != nil {
		t.Fatal(err)
	}
	if err := s.Approve(ctx, "t1", job.ID); err != nil {
		t.Fatalf("replay of approve must be a no-op: %v", err)
	}
	var second *time.Time
	if err := s.pool.QueryRow(ctx, `SELECT approved_at FROM export_jobs WHERE id=$1`, job.ID).Scan(&second); err != nil {
		t.Fatal(err)
	}
	if status := statusOf(t, s, job.ID); status != JobApproved {
		t.Fatalf("status=%d want JobApproved", status)
	}
	if first == nil || second == nil || !first.Equal(*second) {
		t.Fatalf("approved_at must stay %v, got %v", first, second)
	}
}

func TestApproveRejectsNonPendingAndForeignTenant(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	job := pendingJob(t, s)
	if err := s.Reject(ctx, "t1", job.ID); err != nil {
		t.Fatal(err)
	}
	err := s.Approve(ctx, "t1", job.ID)
	var v *Violation
	if !errors.As(err, &v) || v.Code != "EXP_STATE_INVALID" || v.HTTPStatus != 409 {
		t.Fatalf("err=%v want EXP_STATE_INVALID 409", err)
	}
	if status := statusOf(t, s, job.ID); status != JobRejected {
		t.Fatalf("status=%d must stay JobRejected", status)
	}
	// a foreign tenant sees the job as absent and cannot flip its state
	foreign := pendingJob(t, s)
	err = s.Approve(ctx, "t2", foreign.ID)
	if !errors.As(err, &v) || v.Code != "EXP_NOT_FOUND" || v.HTTPStatus != 404 {
		t.Fatalf("err=%v want EXP_NOT_FOUND 404", err)
	}
	if status := statusOf(t, s, foreign.ID); status != JobPending {
		t.Fatalf("cross-tenant approve changed status to %d", status)
	}
}

func TestRejectPendingJob(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	job := pendingJob(t, s)
	if err := s.Reject(ctx, "t1", job.ID); err != nil {
		t.Fatalf("reject: %v", err)
	}
	if status := statusOf(t, s, job.ID); status != JobRejected {
		t.Fatalf("status=%d want JobRejected(%d)", status, JobRejected)
	}
	// replay stays a no-op
	if err := s.Reject(ctx, "t1", job.ID); err != nil {
		t.Fatalf("replay of reject must be a no-op: %v", err)
	}
	if status := statusOf(t, s, job.ID); status != JobRejected {
		t.Fatalf("status=%d want JobRejected", status)
	}
}

func TestRejectApprovedJobFails(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	job := pendingJob(t, s)
	if err := s.Approve(ctx, "t1", job.ID); err != nil {
		t.Fatal(err)
	}
	err := s.Reject(ctx, "t1", job.ID)
	var v *Violation
	if !errors.As(err, &v) || v.Code != "EXP_STATE_INVALID" || v.HTTPStatus != 409 {
		t.Fatalf("err=%v want EXP_STATE_INVALID 409", err)
	}
	if status := statusOf(t, s, job.ID); status != JobApproved {
		t.Fatalf("status=%d must stay JobApproved", status)
	}
	if _, err := s.Get(ctx, "t2", job.ID); err == nil {
		t.Fatal("cross-tenant read must stay rejected")
	}
	err = s.Reject(ctx, "t2", job.ID)
	if !errors.As(err, &v) || v.Code != "EXP_NOT_FOUND" {
		t.Fatalf("err=%v want EXP_NOT_FOUND", err)
	}
}

func TestUnknownJobLifecycleTransitions(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	var v *Violation
	if err := s.Approve(ctx, "t1", "01NOTAJOBID"); !errors.As(err, &v) || v.Code != "EXP_NOT_FOUND" || v.HTTPStatus != 404 {
		t.Fatalf("approve err=%v want EXP_NOT_FOUND 404", err)
	}
	if err := s.Reject(ctx, "t1", "01NOTAJOBID"); !errors.As(err, &v) || v.Code != "EXP_NOT_FOUND" || v.HTTPStatus != 404 {
		t.Fatalf("reject err=%v want EXP_NOT_FOUND 404", err)
	}
}

// setApprovedAt backdates the approval instant so the sweep window can be
// crossed deterministically instead of sleeping for LinkTTL.
func setApprovedAt(t *testing.T, s *Store, jobID string, at time.Time) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(),
		`UPDATE export_jobs SET approved_at=$1 WHERE id=$2`, at.UTC(), jobID); err != nil {
		t.Fatal(err)
	}
}

func TestExpireStaleSweepsUnrenderedApprovedJobs(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	stale := pendingJob(t, s)
	if err := s.Approve(ctx, "t1", stale.ID); err != nil {
		t.Fatal(err)
	}
	setApprovedAt(t, s, stale.ID, now.Add(-25*time.Hour))

	fresh := pendingJob(t, s)
	if err := s.Approve(ctx, "t1", fresh.ID); err != nil {
		t.Fatal(err)
	}
	setApprovedAt(t, s, fresh.ID, now.Add(-time.Hour))

	n, err := s.ExpireStale(ctx, now)
	if err != nil {
		t.Fatalf("expire: %v", err)
	}
	if n != 1 {
		t.Fatalf("expired=%d want 1 (only the out-of-window approved job)", n)
	}
	if status := statusOf(t, s, stale.ID); status != JobExpired {
		t.Fatalf("stale status=%d want JobExpired(%d)", status, JobExpired)
	}
	if status := statusOf(t, s, fresh.ID); status != JobApproved {
		t.Fatalf("fresh status=%d want JobApproved", status)
	}
	// the sweep is idempotent: a second pass finds nothing left to expire
	again, err := s.ExpireStale(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if again != 0 {
		t.Fatalf("second sweep expired=%d want 0", again)
	}
	// an expired job can never render
	s.SetDataSource(&fakeSource{rows: []Row{{"id": "b1"}}})
	s.SetFileStore(newMemoryFiles())
	_, err = s.Render(ctx, "t1", stale.ID)
	var v *Violation
	if !errors.As(err, &v) || v.Code != "EXP_NOT_APPROVED" {
		t.Fatalf("render of expired job err=%v want EXP_NOT_APPROVED", err)
	}
}

func TestExpireStaleSkipsRenderedAndPendingJobs(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	// a pending job was never approved: it is the approval centre's problem,
	// not the expiry sweep's.
	pending := pendingJob(t, s)
	setApprovedAt(t, s, pending.ID, now.Add(-25*time.Hour))

	// a rendered job leaves the "approved but unrendered" sweep scope entirely.
	ready := pendingJob(t, s)
	if err := s.Approve(ctx, "t1", ready.ID); err != nil {
		t.Fatal(err)
	}
	setApprovedAt(t, s, ready.ID, now.Add(-25*time.Hour))
	s.SetDataSource(&fakeSource{rows: []Row{{"id": "b1"}}})
	s.SetFileStore(newMemoryFiles())
	if _, err := s.Render(ctx, "t1", ready.ID); err != nil {
		t.Fatalf("render: %v", err)
	}

	n, err := s.ExpireStale(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("expired=%d want 0", n)
	}
	if status := statusOf(t, s, pending.ID); status != JobPending {
		t.Fatalf("pending status=%d want JobPending", status)
	}
	if status := statusOf(t, s, ready.ID); status != JobReady {
		t.Fatalf("ready status=%d want JobReady", status)
	}
}

// TestApproveEnablesRenderWithoutRawSQL is the contract the downstream windows
// code against: Approve is the production writer for JobPending→JobApproved, so
// Render consumes the job with no test-only UPDATE.
func TestApproveEnablesRenderWithoutRawSQL(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	job := pendingJob(t, s)
	if err := s.Approve(ctx, "t1", job.ID); err != nil {
		t.Fatal(err)
	}
	files := newMemoryFiles()
	s.SetDataSource(&fakeSource{rows: []Row{{"id": "u1"}}})
	s.SetFileStore(files)
	n, err := s.Render(ctx, "t1", job.ID)
	if err != nil || n != 1 {
		t.Fatalf("rows=%d err=%v want 1 rendered row", n, err)
	}
	if status := statusOf(t, s, job.ID); status != JobReady {
		t.Fatalf("status=%d want JobReady", status)
	}
}
