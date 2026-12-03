package approval

import (
	"context"
	"errors"
	"testing"
)

func TestStartIsIdempotentPerObject(t *testing.T) {
	pool, schema := newTestEnv(t)
	seedFlow(t, pool, "bob.supplement", 1, `[{"step_no":1,"mode":"any","approvers":["sup1"]}]`)
	s, err := NewStore(pool, Config{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a1, created, err := s.Start(ctx, "t1", "bob.supplement", "bet_adjustment", "adj1", "ops1", map[string]any{"diff_minor": 100})
	if err != nil || !created || a1.ID == "" {
		t.Fatalf("first start created=%v a=%+v err=%v", created, a1, err)
	}
	a2, created, err := s.Start(ctx, "t1", "bob.supplement", "bet_adjustment", "adj1", "ops1", map[string]any{"diff_minor": 999})
	if err != nil || created || a2.ID != a1.ID {
		t.Fatalf("replay created=%v id=%s want %s err=%v", created, a2.ID, a1.ID, err)
	}
	var payload string
	if err := pool.QueryRow(ctx, `SELECT payload::text FROM approvals WHERE id=$1`, a1.ID).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if !contains(payload, "100") || contains(payload, "999") {
		t.Fatalf("replay must not overwrite payload: %s", payload)
	}
}

func TestStartFreezesFlowVersion(t *testing.T) {
	pool, schema := newTestEnv(t)
	seedFlow(t, pool, "cms.content", 1, `[{"step_no":1,"mode":"any","approvers":["rev1"]}]`)
	s, _ := NewStore(pool, Config{Schema: schema})
	ctx := context.Background()
	a, _, err := s.Start(ctx, "t1", "cms.content", "content", "c1", "ops1", nil)
	if err != nil {
		t.Fatal(err)
	}
	seedFlow(t, pool, "cms.content", 2, `[{"step_no":1,"mode":"all","approvers":["rev1","rev2"]},{"step_no":2,"mode":"any","approvers":["boss"]}]`)
	var version int
	var steps int
	if err := pool.QueryRow(ctx, `SELECT flow_version FROM approvals WHERE id=$1`, a.ID).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 1 {
		t.Fatalf("flow_version=%d want 1 (frozen at start)", version)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM approval_steps WHERE approval_id=$1`, a.ID).Scan(&steps); err != nil {
		t.Fatal(err)
	}
	if steps != 1 {
		t.Fatalf("steps=%d want 1 from v1, not 2 from v2", steps)
	}
}

// TestStartRejectsCountersignOverTwo pins the 会签 capacity limit: approval_steps
// records one acted_by per step, so an "all" step with three or more approvers
// can never be counted as complete and would silently time out after everyone
// legitimately approved. Start must refuse to materialise such a flow.
func TestStartRejectsCountersignOverTwo(t *testing.T) {
	pool, schema := newTestEnv(t)
	seedFlow(t, pool, "bob.supplement", 1,
		`[{"step_no":1,"mode":"any","approvers":["sup1"]},{"step_no":2,"mode":"all","approvers":["fin1","fin2","fin3"]}]`)
	s, err := NewStore(pool, Config{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = s.Start(context.Background(), "t1", "bob.supplement", "bet_adjustment", "adj1", "ops1", nil)
	var v *Violation
	if !errors.As(err, &v) || v.Code != "ADM_APPROVAL_FLOW_INVALID" || v.HTTPStatus != 422 {
		t.Fatalf("err=%v want ADM_APPROVAL_FLOW_INVALID 422", err)
	}
	// nothing may be left behind: a rejected flow must not persist steps
	var steps int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM approval_steps`).Scan(&steps); err != nil {
		t.Fatal(err)
	}
	if steps != 0 {
		t.Fatalf("steps=%d want 0 (rejected flow leaves no steps)", steps)
	}
}

func TestStartAcceptsCountersignWithTwoApprovers(t *testing.T) {
	pool, schema := newTestEnv(t)
	seedFlow(t, pool, "bob.supplement", 1, `[{"step_no":1,"mode":"all","approvers":["fin1","fin2"]}]`)
	s, err := NewStore(pool, Config{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	a, created, err := s.Start(context.Background(), "t1", "bob.supplement", "bet_adjustment", "adj1", "ops1", nil)
	if err != nil || !created || a.ID == "" {
		t.Fatalf("a=%+v created=%v err=%v want two-approver all step accepted", a, created, err)
	}
}

// TestStartAnyModeAllowsManyApprovers: the limit is a 会签 counting limit only,
// 或签 steps still terminate on the first approval however long the list is.
func TestStartAnyModeAllowsManyApprovers(t *testing.T) {
	pool, schema := newTestEnv(t)
	seedFlow(t, pool, "bob.supplement", 1,
		`[{"step_no":1,"mode":"any","approvers":["sup1","sup2","sup3","sup4"]}]`)
	s, err := NewStore(pool, Config{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Start(context.Background(), "t1", "bob.supplement", "bet_adjustment", "adj1", "ops1", nil); err != nil {
		t.Fatalf("any-mode with 4 approvers must start: %v", err)
	}
}

func TestStartUnknownFlowFails(t *testing.T) {
	pool, schema := newTestEnv(t)
	s, _ := NewStore(pool, Config{Schema: schema})
	_, _, err := s.Start(context.Background(), "t1", "nope", "o", "o1", "u1", nil)
	if !errors.Is(err, ErrFlowNotFound) {
		t.Fatalf("err=%v want ErrFlowNotFound", err)
	}
}

func contains(haystack, needle string) bool {
	return len(haystack) >= len(needle) && (haystack == needle ||
		len(needle) == 0 || indexOf(haystack, needle) >= 0)
}

func indexOf(haystack, needle string) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return i
		}
	}
	return -1
}
