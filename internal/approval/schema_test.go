package approval

import (
	"context"
	"testing"
)

func TestSchemaRejectsDuplicateOpenApproval(t *testing.T) {
	pool, _ := newTestEnv(t)
	ctx := context.Background()
	seedFlow(t, pool, "bob.supplement", 1, `[{"step_no":1,"mode":"any","approvers":["sup1"]}]`)
	insert := `INSERT INTO approvals (id,tenant_id,flow_code,flow_version,object_type,object_id,status,requested_by)
		VALUES ($1,'t1','bob.supplement',1,'bet_adjustment','adj1',1,'ops1')`
	if _, err := pool.Exec(ctx, insert, "a1"); err != nil {
		t.Fatalf("first insert: %v", err)
	}
	if _, err := pool.Exec(ctx, insert, "a2"); err == nil {
		t.Fatal("expected partial unique index to reject second open approval")
	}
	if _, err := pool.Exec(ctx, `UPDATE approvals SET status=2 WHERE id='a1'`); err != nil {
		t.Fatalf("close first: %v", err)
	}
	if _, err := pool.Exec(ctx, insert, "a3"); err != nil {
		t.Fatalf("closed approval must not block new one: %v", err)
	}
}

func TestSchemaRejectsInvalidStepMode(t *testing.T) {
	pool, _ := newTestEnv(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO approvals (id,tenant_id,flow_code,flow_version,object_type,object_id,status,requested_by)
		VALUES ('a1','t1','f',1,'o','o1',1,'u1')`); err != nil {
		t.Fatalf("insert approval: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO approval_steps (approval_id,step_no,mode,approvers)
		VALUES ('a1',1,'maybe','["u1"]'::jsonb)`); err == nil {
		t.Fatal("expected mode CHECK to reject 'maybe'")
	}
}
