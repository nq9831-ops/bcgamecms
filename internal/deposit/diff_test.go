package deposit

import (
	"context"
	"testing"
)

func TestRecordDiffDeduplicates(t *testing.T) {
	s, _ := setupDepositFull(t)
	ctx := context.Background()
	oid := "ord-1"
	for i := 0; i < 2; i++ {
		if err := s.recordDiff(ctx, diffInsert{TenantID: "t1", Type: DiffTypeAmountMismatch, OrderID: &oid}); err != nil {
			t.Fatalf("recordDiff: %v", err)
		}
	}
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM deposit_diffs WHERE order_id = 'ord-1'`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 1 {
		t.Fatalf("diffs = %d, want 1 (dedupe)", n)
	}
}

func TestListDiffs(t *testing.T) {
	s, _ := setupDepositFull(t)
	ctx := context.Background()
	oid1, oid2 := "ord-1", "ord-2"
	_ = s.recordDiff(ctx, diffInsert{TenantID: "t1", Type: DiffTypeAmountMismatch, OrderID: &oid1})
	_ = s.recordDiff(ctx, diffInsert{TenantID: "t1", Type: DiffTypeOverpayment, OrderID: &oid2})
	diffs, err := s.ListDiffs(ctx, "t1", 0, 10)
	if err != nil || len(diffs) != 2 {
		t.Fatalf("ListDiffs = %d, %v; want 2, nil", len(diffs), err)
	}
	pending, err := s.ListDiffs(ctx, "t1", DiffStatusPending, 10)
	if err != nil || len(pending) != 2 {
		t.Fatalf("pending = %d, %v; want 2", len(pending), err)
	}
}

func TestManualCreditDualReview(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()
	// 造一个金额不符挂账单
	orderID, _ := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "key-1")
	_ = s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-1", orderID, "paid", 999)
	var diffID int64
	_ = s.pool.QueryRow(ctx, `SELECT id FROM deposit_diffs WHERE order_id = $1`, orderID).Scan(&diffID)

	// 未申请不能批准
	if err := s.ApproveManualCredit(ctx, lg, "t1", diffID, "op2", "ok"); err == nil {
		t.Fatal("approve before request must fail")
	}
	if err := s.RequestManualCredit(ctx, "t1", diffID, "op1", "通道流水核对一致"); err != nil {
		t.Fatalf("request: %v", err)
	}
	// 同人复核被拒
	if err := s.ApproveManualCredit(ctx, lg, "t1", diffID, "op1", "self"); err == nil {
		t.Fatal("same operator approve must fail")
	}
	if err := s.ApproveManualCredit(ctx, lg, "t1", diffID, "op2", "双人复核通过"); err != nil {
		t.Fatalf("approve: %v", err)
	}
	// 钱包入账 1000（fee=0），订单 7→4，差异关闭
	walletID, _ := lg.CreateAccount(ctx, "t1", "u1", "CNY")
	av, _, _, _, _ := lg.GetBalance(ctx, walletID)
	if av != 1000 {
		t.Fatalf("available = %d, want 1000", av)
	}
	var orderStatus, diffStatus int16
	_ = s.pool.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id = $1`, orderID).Scan(&orderStatus)
	_ = s.pool.QueryRow(ctx, `SELECT status FROM deposit_diffs WHERE id = $1`, diffID).Scan(&diffStatus)
	if orderStatus != 4 || diffStatus != 3 {
		t.Fatalf("order/diff = %d/%d, want 4/3", orderStatus, diffStatus)
	}
	// 重复批准：拒绝且不重复入账
	if err := s.ApproveManualCredit(ctx, lg, "t1", diffID, "op3", "again"); err == nil {
		t.Fatal("second approve must fail")
	}
	av2, _, _, _, _ := lg.GetBalance(ctx, walletID)
	if av2 != 1000 {
		t.Fatalf("available after second approve = %d, want 1000", av2)
	}
}

func TestRejectDiffClosesParkedOrder(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()

	orderID, _ := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "key-1")
	_ = s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-1", orderID, "paid", 999)
	var diffID int64
	if err := s.pool.QueryRow(ctx, `SELECT id FROM deposit_diffs WHERE order_id = $1`, orderID).Scan(&diffID); err != nil {
		t.Fatalf("query diff: %v", err)
	}

	if err := s.RejectDiff(ctx, "t1", diffID, "op1", "通道确认未到账，关单"); err != nil {
		t.Fatalf("reject: %v", err)
	}
	var orderStatus, diffStatus int16
	var resolution, approvedBy string
	if err := s.pool.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id = $1`, orderID).Scan(&orderStatus); err != nil {
		t.Fatalf("query order: %v", err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT status, resolution, approved_by FROM deposit_diffs WHERE id = $1`, diffID).
		Scan(&diffStatus, &resolution, &approvedBy); err != nil {
		t.Fatalf("query diff: %v", err)
	}
	if orderStatus != 6 || diffStatus != 3 {
		t.Fatalf("order/diff = %d/%d, want 6/3", orderStatus, diffStatus)
	}
	if approvedBy != "op1" || resolution != "通道确认未到账，关单" {
		t.Fatalf("approved_by/resolution = %q/%q", approvedBy, resolution)
	}
	walletID, _ := lg.CreateAccount(ctx, "t1", "u1", "CNY")
	av, _, _, _, _ := lg.GetBalance(ctx, walletID)
	if av != 0 {
		t.Fatalf("available = %d, want 0 (reject must not credit)", av)
	}
	// 已关闭差异不可重复处理
	if err := s.RejectDiff(ctx, "t1", diffID, "op2", "again"); err == nil {
		t.Fatal("second reject must fail")
	}
}

func TestOverpaymentDiffCannotBeCredited(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()

	// 长款：平台无单，只有通道实收金额，没有可入账的订单.
	_ = s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-x", "missing-order", "paid", 500)
	var diffID int64
	if err := s.pool.QueryRow(ctx, `SELECT id FROM deposit_diffs WHERE order_id = 'missing-order'`).Scan(&diffID); err != nil {
		t.Fatalf("query diff: %v", err)
	}

	if err := s.RequestManualCredit(ctx, "t1", diffID, "op1", "核实长款"); err != nil {
		t.Fatalf("request: %v", err)
	}
	if err := s.ApproveManualCredit(ctx, lg, "t1", diffID, "op2", "同意"); err == nil {
		t.Fatal("overpayment diff without an order must not be creditable")
	}
	var status int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM deposit_diffs WHERE id = $1`, diffID).Scan(&status); err != nil {
		t.Fatalf("query diff: %v", err)
	}
	if status != DiffStatusRequested {
		t.Fatalf("diff status = %d, want 2 (stays awaiting review)", status)
	}
}
