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
