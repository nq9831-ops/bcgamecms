package deposit

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// A requested manual credit is a maker-checker flow: the requester must not be
// able to close or reject the same diff, and every operator note is required
// and bounded.
func TestManualReviewGuardsRequestedDiffAndInput(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()
	orderID, _ := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "guard-1")
	_ = s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-guard", orderID, "paid", 999)
	var diffID int64
	if err := s.pool.QueryRow(ctx, `SELECT id FROM deposit_diffs WHERE order_id=$1`, orderID).Scan(&diffID); err != nil {
		t.Fatalf("query diff: %v", err)
	}
	if err := s.RejectDiff(ctx, "t1", diffID, "op1", "   "); err == nil || !strings.Contains(err.Error(), "reason") {
		t.Fatalf("blank reject reason = %v, want rejection", err)
	}
	if err := s.RequestManualCredit(ctx, "t1", diffID, "op1", "  "); err == nil {
		t.Fatal("blank request reason accepted")
	}
	if err := s.RequestManualCredit(ctx, "t1", diffID, "op1", strings.Repeat("x", 501)); err == nil {
		t.Fatal("overlong request reason accepted")
	}
	if err := s.RequestManualCredit(ctx, "t1", diffID, "op1", "核对后申请补入"); err != nil {
		t.Fatalf("request: %v", err)
	}
	if err := s.RejectDiff(ctx, "t1", diffID, "op1", "self close attempt"); err == nil || !strings.Contains(err.Error(), "submitted") {
		t.Fatalf("submitter reject after request = %v, want self-review rejection", err)
	}
	if err := s.RejectDiff(ctx, "t1", diffID, "op2", "peer review reject"); err != nil {
		t.Fatalf("peer reject: %v", err)
	}

	orderID2, _ := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "guard-2")
	_ = s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-guard2", orderID2, "paid", 998)
	var diffID2 int64
	if err := s.pool.QueryRow(ctx, `SELECT id FROM deposit_diffs WHERE order_id=$1`, orderID2).Scan(&diffID2); err != nil {
		t.Fatalf("query diff2: %v", err)
	}
	if err := s.RequestManualCredit(ctx, "t1", diffID2, "opA", "request credit"); err != nil {
		t.Fatalf("request2: %v", err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := s.CloseDiffInTx(ctx, tx, "t1", diffID2, DiffClosure{OperatorID: "opA", Resolution: "self close"}); err == nil || !strings.Contains(err.Error(), "submitted") {
		t.Fatalf("submitter close after request = %v, want rejection", err)
	}
	if err := s.CloseDiffInTx(ctx, tx, "t1", diffID2, DiffClosure{OperatorID: "opB", Resolution: "   "}); err == nil || !strings.Contains(err.Error(), "resolution") {
		t.Fatalf("blank resolution = %v, want rejection", err)
	}
	if err := s.CloseDiffInTx(ctx, tx, "t1", diffID2, DiffClosure{OperatorID: "opB", Resolution: "peer closed"}); err != nil {
		t.Fatalf("peer close: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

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
	if err := s.pool.QueryRow(ctx, `
		SELECT id FROM deposit_diffs
		WHERE channel_order_id = 'ch-order-x' AND order_id IS NULL`).Scan(&diffID); err != nil {
		t.Fatalf("query orderless overpayment diff by channel order: %v", err)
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

func TestListDiffsBefore(t *testing.T) {
	s, _ := setupDepositFull(t)
	ctx := context.Background()
	base := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		id      int64
		tenant  string
		status  int16
		created time.Time
	}{
		{1, "t1", DiffStatusPending, base.Add(-time.Hour)},
		{2, "t1", DiffStatusPending, base},
		{3, "t1", DiffStatusRequested, base.Add(-2 * time.Hour)},
		{4, "t2", DiffStatusPending, base.Add(-3 * time.Hour)},
	} {
		if _, err := s.pool.Exec(ctx, `
			INSERT INTO deposit_diffs (id, tenant_id, type, status, created_at)
			VALUES ($1, $2, 2, $3, $4)`, row.id, row.tenant, row.status, row.created); err != nil {
			t.Fatalf("seed diff: %v", err)
		}
	}

	diffs, err := s.ListDiffsBefore(ctx, "t1", DiffStatusPending, base, 10)
	if err != nil {
		t.Fatalf("ListDiffsBefore: %v", err)
	}
	if len(diffs) != 1 || diffs[0].ID != 1 {
		t.Fatalf("diffs = %+v, want only strictly older pending diff 1", diffs)
	}
	all, err := s.ListDiffsBefore(ctx, "t1", 0, base, 10)
	if err != nil || len(all) != 2 || all[0].ID != 3 || all[1].ID != 1 {
		t.Fatalf("all statuses = %+v, %v; want newest-first ids 3,1", all, err)
	}
}

func TestDiffStatusCounts(t *testing.T) {
	s, _ := setupDepositFull(t)
	ctx := context.Background()
	for _, row := range []struct {
		id     int64
		tenant string
		status int16
	}{
		{1, "t1", DiffStatusRequested},
		{2, "t1", DiffStatusClosed},
		{3, "t1", DiffStatusPending},
		{4, "t1", DiffStatusPending},
		{5, "t2", DiffStatusPending},
	} {
		if _, err := s.pool.Exec(ctx, `
			INSERT INTO deposit_diffs (id, tenant_id, type, status)
			VALUES ($1, $2, 2, $3)`, row.id, row.tenant, row.status); err != nil {
			t.Fatalf("seed diff: %v", err)
		}
	}

	counts, err := s.DiffStatusCounts(ctx, "t1")
	if err != nil {
		t.Fatalf("DiffStatusCounts: %v", err)
	}
	want := []DiffStatusCount{
		{Status: DiffStatusPending, Count: 2},
		{Status: DiffStatusRequested, Count: 1},
		{Status: DiffStatusClosed, Count: 1},
	}
	if len(counts) != len(want) {
		t.Fatalf("counts = %+v, want %+v", counts, want)
	}
	for i := range want {
		if counts[i] != want[i] {
			t.Fatalf("counts = %+v, want %+v", counts, want)
		}
	}
}

func TestRecordOverpaymentInTxIdempotent(t *testing.T) {
	s, _ := setupDepositFull(t)
	ctx := context.Background()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	in := Overpayment{TenantID: "t1", ChannelID: "ch1", ChannelOrderID: "ch-only", Currency: "CNY", AmountMinor: 500}
	id1, err := s.RecordOverpaymentInTx(ctx, tx, in)
	if err != nil {
		t.Fatalf("first RecordOverpaymentInTx: %v", err)
	}
	id2, err := s.RecordOverpaymentInTx(ctx, tx, in)
	if err != nil {
		t.Fatalf("second RecordOverpaymentInTx: %v", err)
	}
	if id1 == 0 || id2 != id1 {
		t.Fatalf("ids = %d/%d, want same non-zero id", id1, id2)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	var count int
	var typ, status int16
	var orderID, userID, platform bool
	var reason string
	var channel, diff int64
	if err := s.pool.QueryRow(ctx, `
		SELECT count(*) OVER (), type, status, order_id IS NULL, user_id IS NULL,
		       platform_minor IS NULL, channel_minor, diff_minor, reason_code
		FROM deposit_diffs WHERE id = $1`, id1).
		Scan(&count, &typ, &status, &orderID, &userID, &platform, &channel, &diff, &reason); err != nil {
		t.Fatalf("query overpayment: %v", err)
	}
	if count != 1 || typ != DiffTypeOverpayment || status != DiffStatusPending ||
		!orderID || !userID || !platform ||
		channel != 500 || diff != -500 || reason != "RECON_CHANNEL_ONLY" {
		t.Fatalf("overpayment = count:%d type:%d status:%d order-null:%t user-null:%t platform-null:%t channel:%d diff:%d reason:%s",
			count, typ, status, orderID, userID, platform, channel, diff, reason)
	}
}

func TestRecordOverpaymentInTxReusesOpenDiff(t *testing.T) {
	for _, status := range []int16{DiffStatusPending, DiffStatusRequested} {
		t.Run(fmt.Sprintf("status_%d", status), func(t *testing.T) {
			s, _ := setupDepositFull(t)
			ctx := context.Background()
			if _, err := s.pool.Exec(ctx, `
				INSERT INTO deposit_diffs
					(tenant_id, type, channel_id, channel_order_id, channel_minor, diff_minor, currency, status)
				VALUES ('t1', $1, 'ch1', 'ch-open', 500, -500, 'CNY', $2)`, DiffTypeOverpayment, status); err != nil {
				t.Fatalf("seed open diff: %v", err)
			}
			tx, err := s.pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(ctx)
			id, err := s.RecordOverpaymentInTx(ctx, tx, Overpayment{
				TenantID: "t1", ChannelID: "ch1", ChannelOrderID: "ch-open", Currency: "CNY", AmountMinor: 500,
			})
			if err != nil || id != 1 {
				t.Fatalf("RecordOverpaymentInTx = %d, %v; want existing open diff id 1", id, err)
			}
			var count int
			if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM deposit_diffs`).Scan(&count); err != nil {
				t.Fatalf("count deposit diffs: %v", err)
			}
			if count != 1 {
				t.Fatalf("deposit diffs = %d, want 1", count)
			}
		})
	}
}

func TestRecordOverpaymentInTxRejectsConflictingDiff(t *testing.T) {
	for _, tc := range []struct {
		name     string
		currency string
		amount   int64
		status   int16
	}{
		{name: "amount changed", currency: "CNY", amount: 501, status: DiffStatusPending},
		{name: "currency changed", currency: "USD", amount: 500, status: DiffStatusPending},
		{name: "diff closed", currency: "CNY", amount: 500, status: DiffStatusClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := setupDepositFull(t)
			ctx := context.Background()
			if _, err := s.pool.Exec(ctx, `
				INSERT INTO deposit_diffs
					(tenant_id, type, channel_id, channel_order_id, channel_minor, diff_minor, currency, status)
				VALUES ('t1', $1, 'ch1', 'ch-conflict', 500, -500, 'CNY', $2)`, DiffTypeOverpayment, tc.status); err != nil {
				t.Fatalf("seed existing diff: %v", err)
			}
			tx, err := s.pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(ctx)
			if _, err := s.RecordOverpaymentInTx(ctx, tx, Overpayment{
				TenantID: "t1", ChannelID: "ch1", ChannelOrderID: "ch-conflict", Currency: tc.currency, AmountMinor: tc.amount,
			}); err == nil {
				t.Fatal("conflicting or closed existing overpayment must be rejected")
			}
			var status int16
			var channelMinor int64
			var currency string
			if err := s.pool.QueryRow(ctx, `
				SELECT status, channel_minor, currency FROM deposit_diffs WHERE id = 1`).
				Scan(&status, &channelMinor, &currency); err != nil {
				t.Fatalf("query existing diff: %v", err)
			}
			if status != tc.status || channelMinor != 500 || currency != "CNY" {
				t.Fatalf("existing diff changed: status=%d channel_minor=%d currency=%s", status, channelMinor, currency)
			}
		})
	}
}

func TestCallbackOverpaymentDeduplicatesReconRecord(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()
	if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-x", "missing-order", "paid", 500); err == nil {
		t.Fatal("unknown order callback must error")
	}
	var callbackDiffID int64
	if err := s.pool.QueryRow(ctx, `
		SELECT id FROM deposit_diffs
		WHERE channel_order_id = 'ch-order-x' AND order_id IS NULL`).Scan(&callbackDiffID); err != nil {
		t.Fatalf("query callback overpayment by channel order: %v", err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	reconDiffID, err := s.RecordOverpaymentInTx(ctx, tx, Overpayment{
		TenantID: "t1", ChannelID: "ch1", ChannelOrderID: "ch-order-x", Currency: "CNY", AmountMinor: 500,
	})
	if err != nil {
		t.Fatalf("RecordOverpaymentInTx after callback: %v", err)
	}
	if reconDiffID != callbackDiffID {
		t.Fatalf("recon diff id = %d, want callback diff id %d", reconDiffID, callbackDiffID)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM deposit_diffs`).Scan(&count); err != nil {
		t.Fatalf("count deposit diffs: %v", err)
	}
	if count != 1 {
		t.Fatalf("deposit diffs = %d, want 1", count)
	}
}

func TestCloseDiffInTxLifecycle(t *testing.T) {
	s, _ := setupDepositFull(t)
	ctx := context.Background()
	for _, row := range []struct {
		id     int64
		status int16
	}{{1, DiffStatusPending}, {2, DiffStatusRequested}, {3, 99}} {
		if _, err := s.pool.Exec(ctx, `INSERT INTO deposit_diffs (id, tenant_id, type, status) VALUES ($1, 't1', 2, $2)`, row.id, row.status); err != nil {
			t.Fatalf("seed diff: %v", err)
		}
	}

	for _, id := range []int64{1, 2} {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if err := s.CloseDiffInTx(ctx, tx, "t1", id, DiffClosure{OperatorID: "op1", Resolution: "channel verified"}); err != nil {
			tx.Rollback(ctx)
			t.Fatalf("close diff %d: %v", id, err)
		}
		if err := s.CloseDiffInTx(ctx, tx, "t1", id, DiffClosure{OperatorID: "op2", Resolution: "second"}); err != nil {
			tx.Rollback(ctx)
			t.Fatalf("idempotent close diff %d: %v", id, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
	}

	var status int16
	var approvedBy, resolution string
	var resolvedAt *time.Time
	if err := s.pool.QueryRow(ctx, `SELECT status, approved_by, resolution, resolved_at FROM deposit_diffs WHERE id = 1`).
		Scan(&status, &approvedBy, &resolution, &resolvedAt); err != nil {
		t.Fatalf("query closed diff: %v", err)
	}
	if status != DiffStatusClosed || approvedBy != "op1" || resolution != "channel verified" || resolvedAt == nil {
		t.Fatalf("closed diff = %d/%q/%q/%v", status, approvedBy, resolution, resolvedAt)
	}

	for _, tc := range []struct {
		name     string
		tenantID string
		diffID   int64
	}{
		{name: "not found", tenantID: "t1", diffID: 404},
		{name: "other tenant", tenantID: "t2", diffID: 1},
		{name: "invalid status", tenantID: "t1", diffID: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := s.pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(ctx)
			if err := s.CloseDiffInTx(ctx, tx, tc.tenantID, tc.diffID, DiffClosure{OperatorID: "op", Resolution: "done"}); err == nil {
				t.Fatal("CloseDiffInTx must fail")
			}
		})
	}
}
