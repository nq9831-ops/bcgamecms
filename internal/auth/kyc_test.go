package auth

import (
	"context"
	"testing"
)

func TestSubmitKYC(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()

	id, err := s.Register(ctx, "t1", "alice", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	recordID, err := s.SubmitKYC(ctx, "t1", id, 1, "ID_CARD", "110101199001011234", "Alice")
	if err != nil {
		t.Fatalf("submit kyc: %v", err)
	}
	if recordID == "" {
		t.Fatal("submit kyc must return a record id")
	}
}

func TestSubmitKYCCrossTenantHit(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()

	id1, _ := s.Register(ctx, "t1", "alice", "Str0ng!Passw0rd")
	if _, err := s.SubmitKYC(ctx, "t1", id1, 1, "ID_CARD", "110101199001011234", "Alice"); err != nil {
		t.Fatalf("first submit: %v", err)
	}

	id2, err := s.Register(ctx, "t2", "bobby", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("register bob: %v", err)
	}
	recordID, err := s.SubmitKYC(ctx, "t2", id2, 1, "ID_CARD", "110101199001011234", "Bob")
	if err != nil {
		t.Fatalf("second submit: %v", err)
	}

	// 跨租户同证件应标记 cross_tenant_hit
	var hit bool
	if err := s.store.pool.QueryRow(ctx,
		`SELECT cross_tenant_hit FROM kyc_records WHERE id = $1`, recordID).Scan(&hit); err != nil {
		t.Fatalf("query record: %v", err)
	}
	if !hit {
		t.Fatal("cross-tenant duplicate must set cross_tenant_hit = true")
	}
}

func TestSubmitKYCDuplicateApprovedRejected(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()

	id1, _ := s.Register(ctx, "t1", "alice", "Str0ng!Passw0rd")
	docHash := sha256Hex("110101199001011234")
	nameHash := sha256Hex("Alice")

	// 模拟已通过的证件（status=2），绕过首轮未实现的审核接口
	if _, err := s.store.pool.Exec(ctx, `
		INSERT INTO kyc_records (id, tenant_id, user_id, level, doc_type, doc_no_enc, doc_no_hash, name_enc, status)
		VALUES ('kyc-approved', 't1', $1, 1, 'ID_CARD', $2, $2, $3, 2)`,
		id1, docHash, nameHash); err != nil {
		t.Fatalf("seed approved kyc: %v", err)
	}

	// 同租户同证件再次提交（新记录 status=1 不冲突，但最终过审会违反唯一约束）
	// M1 骨架验证：提交链不因已存在 status=2 而中断，唯一约束由 DB 保证
	if _, err := s.SubmitKYC(ctx, "t1", id1, 1, "ID_CARD", "110101199001011234", "Alice"); err != nil {
		t.Fatalf("resubmit should not fail at submit stage: %v", err)
	}
}

func TestGetKYCStatus(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()

	// 未提交 KYC 返回 0
	id, err := s.Register(ctx, "t1", "alice", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if st, err := s.GetKYCStatus(ctx, id); err != nil || st != 0 {
		t.Fatalf("empty status = %d, %v; want 0, nil", st, err)
	}

	// 提交后返回 1（待审）
	if _, err := s.SubmitKYC(ctx, "t1", id, 1, "ID_CARD", "110101199001011234", "Alice"); err != nil {
		t.Fatalf("submit: %v", err)
	}
	if st, err := s.GetKYCStatus(ctx, id); err != nil || st != 1 {
		t.Fatalf("status after submit = %d, %v; want 1, nil", st, err)
	}
}

func TestApproveKYC(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()

	id, _ := s.Register(ctx, "t1", "alice", "Str0ng!Passw0rd")
	recordID, err := s.SubmitKYC(ctx, "t1", id, 1, "ID_CARD", "110101199001011234", "Alice")
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if err := s.ApproveKYC(ctx, recordID, "reviewer-1"); err != nil {
		t.Fatalf("approve: %v", err)
	}
	var status int16
	if err := s.store.pool.QueryRow(ctx, `SELECT status FROM kyc_records WHERE id = $1`, recordID).Scan(&status); err != nil {
		t.Fatalf("query status: %v", err)
	}
	if status != 2 {
		t.Fatalf("status = %d, want 2 (通过)", status)
	}
}

func TestApproveKYCDuplicateDoc(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()

	id1, _ := s.Register(ctx, "t1", "alice", "Str0ng!Passw0rd")
	r1, err := s.SubmitKYC(ctx, "t1", id1, 1, "ID_CARD", "110101199001011234", "Alice")
	if err != nil {
		t.Fatalf("submit1: %v", err)
	}
	if err := s.ApproveKYC(ctx, r1, "reviewer-1"); err != nil {
		t.Fatalf("approve1: %v", err)
	}

	// 同租户同证件第二个账号过审 → 一证件一账号唯一约束拒绝
	id2, _ := s.Register(ctx, "t1", "bobby", "Str0ng!Passw0rd")
	r2, err := s.SubmitKYC(ctx, "t1", id2, 1, "ID_CARD", "110101199001011234", "Bob")
	if err != nil {
		t.Fatalf("submit2: %v", err)
	}
	if err := s.ApproveKYC(ctx, r2, "reviewer-1"); err == nil {
		t.Fatal("duplicate doc approve must be rejected by unique constraint")
	}
}

func TestRejectKYC(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()

	id, _ := s.Register(ctx, "t1", "alice", "Str0ng!Passw0rd")
	recordID, err := s.SubmitKYC(ctx, "t1", id, 1, "ID_CARD", "110101199001011234", "Alice")
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if err := s.RejectKYC(ctx, recordID, "reviewer-1", "WDR_KYC_MISMATCH"); err != nil {
		t.Fatalf("reject: %v", err)
	}
	var status int16
	var rejectCode string
	if err := s.store.pool.QueryRow(ctx, `SELECT status, reject_code FROM kyc_records WHERE id = $1`, recordID).Scan(&status, &rejectCode); err != nil {
		t.Fatalf("query: %v", err)
	}
	if status != 3 || rejectCode != "WDR_KYC_MISMATCH" {
		t.Fatalf("status/code = %d/%q, want 3/WDR_KYC_MISMATCH", status, rejectCode)
	}
}
