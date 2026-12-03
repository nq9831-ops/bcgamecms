package approval

import (
	"context"
	"errors"
	"testing"
	"time"
)

type recordingAudit struct{ events []AuditEvent }

func (r *recordingAudit) Record(_ context.Context, e AuditEvent) error {
	r.events = append(r.events, e)
	return nil
}

type recordingNotifier struct{ calls int }

func (r *recordingNotifier) Notify(context.Context, string, string, string, string, string) error {
	r.calls++
	return nil
}

func TestWithdrawOnlyByRequesterBeforeAnyAction(t *testing.T) {
	pool, schema := newTestEnv(t)
	seedFlow(t, pool, "bob.cancel", 1, `[{"step_no":1,"mode":"any","approvers":["sup1"]}]`)
	s, _ := NewStore(pool, Config{Schema: schema})
	ctx := context.Background()
	a, _, err := s.Start(ctx, "t1", "bob.cancel", "bet", "b1", "ops1", nil)
	if err != nil {
		t.Fatal(err)
	}
	err = s.Withdraw(ctx, "t1", a.ID, "sup1")
	var v *Violation
	if !errors.As(err, &v) || v.Code != "ADM_APPROVAL_NOT_REQUESTER" {
		t.Fatalf("non-requester withdraw err=%v", err)
	}
	if err := s.Withdraw(ctx, "t1", a.ID, "ops1"); err != nil {
		t.Fatalf("requester withdraw: %v", err)
	}
	var status int16
	if err := pool.QueryRow(ctx, `SELECT status FROM approvals WHERE id=$1`, a.ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if Status(status) != StatusWithdrawn {
		t.Fatalf("status=%d want withdrawn", status)
	}
}

func TestWithdrawAfterActionFails(t *testing.T) {
	pool, schema := newTestEnv(t)
	seedFlow(t, pool, "bob.cancel", 1, `[{"step_no":1,"mode":"any","approvers":["sup1"]}]`)
	s, _ := NewStore(pool, Config{Schema: schema})
	ctx := context.Background()
	a, _, _ := s.Start(ctx, "t1", "bob.cancel", "bet", "b1", "ops1", nil)
	if _, err := s.Act(ctx, "t1", a.ID, "sup1", true, "ok"); err != nil {
		t.Fatal(err)
	}
	err := s.Withdraw(ctx, "t1", a.ID, "ops1")
	var v *Violation
	if !errors.As(err, &v) || v.Code != "ADM_APPROVAL_ALREADY_ACTED" {
		t.Fatalf("err=%v want ALREADY_ACTED", err)
	}
}

func TestEscalateDueMarksTimeoutAndAudits(t *testing.T) {
	pool, schema := newTestEnv(t)
	seedFlow(t, pool, "export.job", 1, `[{"step_no":1,"mode":"any","approvers":["dpo"]}]`)
	s, _ := NewStore(pool, Config{Schema: schema})
	audit := &recordingAudit{}
	notifier := &recordingNotifier{}
	s.SetAuditSink(audit)
	s.SetNotifier(notifier)
	ctx := context.Background()
	a, _, err := s.Start(ctx, "t1", "export.job", "export_job", "e1", "ops1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE approval_steps SET sla_at = now() - interval '1 minute' WHERE approval_id=$1`, a.ID); err != nil {
		t.Fatal(err)
	}
	n, err := s.EscalateDue(ctx)
	if err != nil || n != 1 {
		t.Fatalf("escalated=%d err=%v want 1", n, err)
	}
	var status int16
	if err := pool.QueryRow(ctx, `SELECT status FROM approvals WHERE id=$1`, a.ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if Status(status) != StatusTimeout {
		t.Fatalf("status=%d want timeout", status)
	}
	if len(audit.events) == 0 {
		t.Fatal("escalation must write audit")
	}
	if notifier.calls == 0 {
		t.Fatal("escalation must notify")
	}
	again, err := s.EscalateDue(ctx)
	if err != nil || again != 0 {
		t.Fatalf("second scan=%d err=%v want 0 (idempotent)", again, err)
	}
}

func TestActWritesAuditAndNotifies(t *testing.T) {
	pool, schema := newTestEnv(t)
	seedFlow(t, pool, "bob.supplement", 1, `[{"step_no":1,"mode":"any","approvers":["sup1"]}]`)
	s, _ := NewStore(pool, Config{Schema: schema})
	audit := &recordingAudit{}
	notifier := &recordingNotifier{}
	s.SetAuditSink(audit)
	s.SetNotifier(notifier)
	ctx := context.Background()
	a, _, _ := s.Start(ctx, "t1", "bob.supplement", "bet_adjustment", "adj1", "ops1", nil)
	if _, err := s.Act(ctx, "t1", a.ID, "sup1", true, "ok"); err != nil {
		t.Fatal(err)
	}
	if len(audit.events) < 2 {
		t.Fatalf("audit events=%d want start + act", len(audit.events))
	}
	if notifier.calls == 0 {
		t.Fatal("requester must be notified of result")
	}
}

func TestDelegateCannotExceedPrincipalScope(t *testing.T) {
	pool, schema := newTestEnv(t)
	s, _ := NewStore(pool, Config{Schema: schema})
	ctx := context.Background()
	now := time.Now().UTC()
	err := s.Delegate(ctx, "t1", "sup1", "ops1", now, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("valid delegate: %v", err)
	}
	err = s.Delegate(ctx, "t1", "sup1", "sup1", now, now.Add(time.Hour))
	var v *Violation
	if !errors.As(err, &v) || v.Code != "ADM_APPROVAL_INVALID" {
		t.Fatalf("self delegate err=%v", err)
	}
}
