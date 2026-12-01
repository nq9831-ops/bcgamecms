package approval

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func startOne(t *testing.T, steps string) (*Store, *pgxpool.Pool, Approval) {
	t.Helper()
	pool, schema := newTestEnv(t)
	seedFlow(t, pool, "bob.supplement", 1, steps)
	s, err := NewStore(pool, Config{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := s.Start(context.Background(), "t1", "bob.supplement", "bet_adjustment", "adj1", "ops1", nil)
	if err != nil {
		t.Fatal(err)
	}
	return s, pool, a
}

func TestActRejectsSelfReview(t *testing.T) {
	s, _, a := startOne(t, `[{"step_no":1,"mode":"any","approvers":["ops1"]}]`)
	_, err := s.Act(context.Background(), "t1", a.ID, "ops1", true, "ok")
	var v *Violation
	if !errors.As(err, &v) || v.Code != "ADM_APPROVAL_SELF_REVIEW" {
		t.Fatalf("err=%v want ADM_APPROVAL_SELF_REVIEW", err)
	}
}

func TestActRejectRequiresComment(t *testing.T) {
	s, _, a := startOne(t, `[{"step_no":1,"mode":"any","approvers":["sup1"]}]`)
	_, err := s.Act(context.Background(), "t1", a.ID, "sup1", false, "")
	var v *Violation
	if !errors.As(err, &v) || v.Code != "ADM_APPROVAL_COMMENT_REQUIRED" {
		t.Fatalf("err=%v want ADM_APPROVAL_COMMENT_REQUIRED", err)
	}
}

func TestActAnyModeApprovesImmediately(t *testing.T) {
	s, pool, a := startOne(t, `[{"step_no":1,"mode":"any","approvers":["sup1","sup2"]}]`)
	got, err := s.Act(context.Background(), "t1", a.ID, "sup2", true, "fine")
	if err != nil || got.Status != StatusApproved {
		t.Fatalf("status=%v err=%v want approved", got.Status, err)
	}
	var finished bool
	if err := pool.QueryRow(context.Background(), `SELECT finished_at IS NOT NULL FROM approvals WHERE id=$1`, a.ID).Scan(&finished); err != nil {
		t.Fatal(err)
	}
	if !finished {
		t.Fatal("finished_at must be set")
	}
}

func TestActAllModeWaitsForEveryone(t *testing.T) {
	s, _, a := startOne(t, `[{"step_no":1,"mode":"all","approvers":["fin1","fin2"]}]`)
	got, err := s.Act(context.Background(), "t1", a.ID, "fin1", true, "ok")
	if err != nil || got.Status != StatusPending {
		t.Fatalf("after first approval status=%v err=%v want pending", got.Status, err)
	}
	got, err = s.Act(context.Background(), "t1", a.ID, "fin2", true, "ok")
	if err != nil || got.Status != StatusApproved {
		t.Fatalf("after second approval status=%v err=%v want approved", got.Status, err)
	}
}

func TestActStepsAreSerial(t *testing.T) {
	s, _, a := startOne(t, `[{"step_no":1,"mode":"any","approvers":["sup1"]},{"step_no":2,"mode":"any","approvers":["fin1"]}]`)
	_, err := s.Act(context.Background(), "t1", a.ID, "fin1", true, "skip ahead")
	var v *Violation
	if !errors.As(err, &v) || v.Code != "ADM_APPROVAL_NOT_APPROVER" {
		t.Fatalf("step2 actor before step1 done: err=%v want NOT_APPROVER", err)
	}
	if _, err := s.Act(context.Background(), "t1", a.ID, "sup1", true, "ok"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Act(context.Background(), "t1", a.ID, "fin1", true, "ok")
	if err != nil || got.Status != StatusApproved {
		t.Fatalf("status=%v err=%v", got.Status, err)
	}
}

func TestActOnClosedApprovalFails(t *testing.T) {
	s, _, a := startOne(t, `[{"step_no":1,"mode":"any","approvers":["sup1"]}]`)
	if _, err := s.Act(context.Background(), "t1", a.ID, "sup1", true, "ok"); err != nil {
		t.Fatal(err)
	}
	_, err := s.Act(context.Background(), "t1", a.ID, "sup1", true, "again")
	var v *Violation
	if !errors.As(err, &v) || v.Code != "ADM_APPROVAL_STATE_INVALID" {
		t.Fatalf("err=%v want STATE_INVALID", err)
	}
}

func TestActSameActorCannotActTwice(t *testing.T) {
	s, _, a := startOne(t, `[{"step_no":1,"mode":"all","approvers":["fin1","fin2"]}]`)
	if _, err := s.Act(context.Background(), "t1", a.ID, "fin1", true, "ok"); err != nil {
		t.Fatal(err)
	}
	_, err := s.Act(context.Background(), "t1", a.ID, "fin1", false, "i changed my mind")
	var v *Violation
	if !errors.As(err, &v) || v.Code != "ADM_APPROVAL_STATE_INVALID" {
		t.Fatalf("err=%v want STATE_INVALID for actor who already acted", err)
	}
}

func TestActNotFoundFails(t *testing.T) {
	s, _, _ := startOne(t, `[{"step_no":1,"mode":"any","approvers":["sup1"]}]`)
	_, err := s.Act(context.Background(), "t1", "no-such-approval", "sup1", true, "ok")
	var v *Violation
	if !errors.As(err, &v) || v.Code != "ADM_APPROVAL_NOT_FOUND" {
		t.Fatalf("err=%v want NOT_FOUND", err)
	}
}

func TestAddApproverAndTransfer(t *testing.T) {
	s, pool, a := startOne(t, `[{"step_no":1,"mode":"all","approvers":["fin1","fin2"]}]`)
	ctx := context.Background()
	if err := s.AddApprover(ctx, "t1", a.ID, "fin1", "fin3"); err != nil {
		t.Fatal(err)
	}
	// replaying the add must not duplicate the approver
	if err := s.AddApprover(ctx, "t1", a.ID, "fin1", "fin3"); err != nil {
		t.Fatal(err)
	}
	if err := s.Transfer(ctx, "t1", a.ID, "fin2", "fin4"); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err := pool.QueryRow(ctx, `SELECT approvers FROM approval_steps WHERE approval_id=$1 AND step_no=1`, a.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var approvers []string
	if err := json.Unmarshal(raw, &approvers); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"fin1": true, "fin3": true, "fin4": true}
	if len(approvers) != len(want) {
		t.Fatalf("approvers=%v want fin1,fin3,fin4", approvers)
	}
	for _, item := range approvers {
		if !want[item] {
			t.Fatalf("approvers=%v contains unexpected %q", approvers, item)
		}
	}
	// the requester cannot be added as an approver
	if err := s.AddApprover(ctx, "t1", a.ID, "fin1", "ops1"); err == nil {
		t.Fatal("adding requester must fail")
	} else {
		var v *Violation
		if !errors.As(err, &v) || v.Code != "ADM_APPROVAL_SELF_REVIEW" {
			t.Fatalf("err=%v want SELF_REVIEW", err)
		}
	}
	// a non-approver cannot transfer
	if err := s.Transfer(ctx, "t1", a.ID, "nobody", "fin9"); err == nil {
		t.Fatal("non-approver transfer must fail")
	} else {
		var v *Violation
		if !errors.As(err, &v) || v.Code != "ADM_APPROVAL_NOT_APPROVER" {
			t.Fatalf("err=%v want NOT_APPROVER", err)
		}
	}
}
