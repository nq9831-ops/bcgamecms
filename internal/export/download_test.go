package export

import (
	"context"
	"errors"
	"testing"
	"time"
)

func readyJob(t *testing.T, s *Store) Job {
	t.Helper()
	ctx := context.Background()
	job, err := s.Request(ctx, "t1", "ops1", "对账", "bets", map[string]any{}, 1)
	if err != nil {
		t.Fatal(err)
	}
	approveJob(t, s, job.ID)
	s.SetDataSource(&fakeSource{rows: []Row{{"id": "b1"}}})
	s.SetFileStore(newMemoryFiles())
	if _, err := s.Render(ctx, "t1", job.ID); err != nil {
		t.Fatal(err)
	}
	return job
}

func TestTokenIsOneTimeAndExpires(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	job := readyJob(t, s)
	token, expires, err := s.IssueToken(ctx, "t1", job.ID)
	if err != nil || token == "" {
		t.Fatalf("token=%q err=%v", token, err)
	}
	if expires.Before(time.Now().UTC().Add(23 * time.Hour)) {
		t.Fatalf("expires=%v want ~24h", expires)
	}
	rc, err := s.ConsumeToken(ctx, "t1", token)
	if err != nil {
		t.Fatalf("first consume: %v", err)
	}
	_ = rc.Close()
	_, err = s.ConsumeToken(ctx, "t1", token)
	var v *Violation
	if !errors.As(err, &v) || v.Code != "EXP_TOKEN_USED" {
		t.Fatalf("second consume err=%v want EXP_TOKEN_USED", err)
	}
}

func TestTamperedTokenRejected(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	job := readyJob(t, s)
	token, _, err := s.IssueToken(ctx, "t1", job.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.ConsumeToken(ctx, "t1", token+"x")
	var v *Violation
	if !errors.As(err, &v) || v.Code != "EXP_TOKEN_INVALID" {
		t.Fatalf("err=%v want EXP_TOKEN_INVALID", err)
	}
}

func TestExpiredTokenRejected(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	job := readyJob(t, s)
	token, _, err := s.IssueToken(ctx, "t1", job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE export_jobs SET expires_at = now() - interval '1 minute' WHERE id=$1`, job.ID); err != nil {
		t.Fatal(err)
	}
	_, err = s.ConsumeToken(ctx, "t1", token)
	var v *Violation
	if !errors.As(err, &v) || v.Code != "EXP_TOKEN_EXPIRED" {
		t.Fatalf("err=%v want EXP_TOKEN_EXPIRED", err)
	}
}

func TestCrossTenantTokenRejected(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	job := readyJob(t, s)
	token, _, _ := s.IssueToken(ctx, "t1", job.ID)
	_, err := s.ConsumeToken(ctx, "t2", token)
	var v *Violation
	if !errors.As(err, &v) || v.Code != "EXP_TOKEN_INVALID" {
		t.Fatalf("err=%v want EXP_TOKEN_INVALID", err)
	}
}
