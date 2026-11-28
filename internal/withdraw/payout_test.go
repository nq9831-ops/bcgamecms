package withdraw

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"bcgame/internal/ledger"
)

type reviewFunc func(context.Context, ReviewInput) (ReviewResult, error)

func (f reviewFunc) Review(ctx context.Context, in ReviewInput) (ReviewResult, error) {
	return f(ctx, in)
}

type fakePayoutAdapter struct {
	mu                sync.Mutex
	submitErr         error
	queryErr          error
	acceptBeforeError bool
	result            PayoutResult
	queryResult       PayoutResult
	submitCalls       int
	queryCalls        int
	requests          []PayoutRequest
	accepted          map[string]PayoutResult
}

func newFakePayoutAdapter(result PayoutResult) *fakePayoutAdapter {
	return &fakePayoutAdapter{result: result, queryResult: result, accepted: make(map[string]PayoutResult)}
}

func (f *fakePayoutAdapter) Submit(ctx context.Context, in PayoutRequest) (PayoutResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.submitCalls++
	f.requests = append(f.requests, in)
	if f.submitErr != nil {
		if f.acceptBeforeError {
			f.accepted[in.IdempotencyKey] = f.result
		}
		return PayoutResult{}, f.submitErr
	}
	if prior, ok := f.accepted[in.IdempotencyKey]; ok {
		return prior, nil
	}
	f.accepted[in.IdempotencyKey] = f.result
	return f.result, nil
}

func (f *fakePayoutAdapter) Query(ctx context.Context, in PayoutRequest) (PayoutResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queryCalls++
	f.requests = append(f.requests, in)
	if f.queryErr != nil {
		return PayoutResult{}, f.queryErr
	}
	if f.queryResult.Status != 0 {
		return f.queryResult, nil
	}
	if prior, ok := f.accepted[in.IdempotencyKey]; ok {
		return prior, nil
	}
	return f.queryResult, nil
}

func approvedWithdrawal(t *testing.T, s *Store, lg *ledger.Store, key string) (string, int64) {
	t.Helper()
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	payeeID := seedPayee(t, s, "t1", "u1")
	orderID, err := s.CreateWithdrawalOrder(ctx, lg, "t1", "u1", payeeID, "CNY", 1000, 20, key)
	if err != nil {
		t.Fatalf("create withdrawal: %v", err)
	}
	if err := s.ApproveWithdrawal(ctx, "t1", orderID, "maker", nil); err != nil {
		t.Fatalf("approve withdrawal: %v", err)
	}
	return orderID, walletID
}

func queryStatus(t *testing.T, s *Store, orderID string) int16 {
	t.Helper()
	var status int16
	if err := s.pool.QueryRow(context.Background(), `SELECT status FROM withdrawal_orders WHERE id = $1`, orderID).Scan(&status); err != nil {
		t.Fatalf("query withdrawal status: %v", err)
	}
	return status
}

func TestApproveWithdrawalFromPendingStates(t *testing.T) {
	for _, initial := range []int16{1, 2} {
		t.Run(fmt.Sprintf("status_%d", initial), func(t *testing.T) {
			s, lg := setupWithdraw(t)
			ctx := context.Background()
			seedWallet(t, lg, "t1", "u1", "CNY", 10000)
			payeeID := seedPayee(t, s, "t1", "u1")
			orderID, err := s.CreateWithdrawalOrder(ctx, lg, "t1", "u1", payeeID, "CNY", 1000, 0, fmt.Sprintf("approve-%d", initial))
			if err != nil {
				t.Fatalf("create: %v", err)
			}
			if _, err := s.pool.Exec(ctx, `UPDATE withdrawal_orders SET status = $2 WHERE id = $1`, orderID, initial); err != nil {
				t.Fatalf("set initial status: %v", err)
			}
			if err := s.ApproveWithdrawal(ctx, "t1", orderID, "reviewer-1", nil); err != nil {
				t.Fatalf("approve: %v", err)
			}
			if status := queryStatus(t, s, orderID); status != 3 {
				t.Fatalf("status = %d, want 3", status)
			}
			var action, operator string
			var approvedAt *string
			if err := s.pool.QueryRow(ctx, `SELECT action, operator_id, approved_at::text FROM withdrawal_approvals a JOIN withdrawal_orders o ON o.id = a.withdrawal_id WHERE o.id = $1`, orderID).Scan(&action, &operator, &approvedAt); err != nil {
				t.Fatalf("query approval: %v", err)
			}
			if action != "approve" || operator != "reviewer-1" || approvedAt == nil {
				t.Fatalf("approval = %s/%s/%v", action, operator, approvedAt)
			}
			if err := s.ApproveWithdrawal(ctx, "t1", orderID, "reviewer-1", nil); err != nil {
				t.Fatalf("repeat approve: %v", err)
			}
		})
	}
}

func TestApproveWithdrawalReviewerRejectionLeavesNoApproval(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	payeeID := seedPayee(t, s, "t1", "u1")
	orderID, err := s.CreateWithdrawalOrder(ctx, lg, "t1", "u1", payeeID, "CNY", 1000, 0, "review-reject")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	reviewer := reviewFunc(func(context.Context, ReviewInput) (ReviewResult, error) {
		return ReviewResult{Approved: false, ReasonCode: "KYC_REQUIRED"}, nil
	})
	if err := s.ApproveWithdrawal(ctx, "t1", orderID, "reviewer-1", reviewer); err == nil {
		t.Fatal("reviewer rejection must fail approval")
	}
	if status := queryStatus(t, s, orderID); status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM withdrawal_approvals WHERE withdrawal_id = $1`, orderID).Scan(&count); err != nil {
		t.Fatalf("count approvals: %v", err)
	}
	if count != 0 {
		t.Fatalf("approvals = %d, want 0", count)
	}
}

func TestPayoutSuccessCapturesSettlesAndConfirms(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	orderID, walletID := approvedWithdrawal(t, s, lg, "payout-success")
	adapter := newFakePayoutAdapter(PayoutResult{Status: PayoutSucceeded, Reference: "channel-ok"})

	attempt, err := s.StartPayout(ctx, lg, adapter, "t1", orderID, "bank", "payer")
	if err != nil {
		t.Fatalf("start payout: %v", err)
	}
	if attempt.Status != PayoutSucceeded || attempt.ID == 0 || attempt.AttemptNo != 1 {
		t.Fatalf("attempt = %+v", attempt)
	}
	if status := queryStatus(t, s, orderID); status != 4 {
		t.Fatalf("status after submit = %d, want 4", status)
	}
	av, fr, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil || av != 9000 || fr != 0 {
		t.Fatalf("balance after capture = %d/%d, %v; want 9000/0", av, fr, err)
	}
	if adapter.requests[0].IdempotencyKey != "withdraw-payout:"+orderID+":1" || adapter.requests[0].AmountMinor != 980 {
		t.Fatalf("payout request = %+v", adapter.requests[0])
	}

	confirmed, err := s.ConfirmPayout(ctx, lg, adapter, "t1", orderID, "payer")
	if err != nil {
		t.Fatalf("confirm payout: %v", err)
	}
	if confirmed.Status != PayoutSucceeded || confirmed.Reference != "channel-ok" {
		t.Fatalf("confirmed = %+v", confirmed)
	}
	if status := queryStatus(t, s, orderID); status != 5 {
		t.Fatalf("status after confirm = %d, want 5", status)
	}
	av, fr, _, _, _ = lg.GetBalance(ctx, walletID)
	if av != 9000 || fr != 0 {
		t.Fatalf("balance after settle = %d/%d, want 9000/0", av, fr)
	}
	transitID, _ := lg.EnsurePlatformAccount(ctx, "t1", "CHANNEL_IN_TRANSIT", "CNY")
	bankID, _ := lg.EnsurePlatformAccount(ctx, "t1", "BANK_SETTLEMENT", "CNY")
	revenueID, _ := lg.EnsurePlatformAccount(ctx, "t1", "PLATFORM_REVENUE", "CNY")
	transitBalance, _, _, _, _ := lg.GetBalance(ctx, transitID)
	bankBalance, _, _, _, _ := lg.GetBalance(ctx, bankID)
	revenueBalance, _, _, _, _ := lg.GetBalance(ctx, revenueID)
	if transitBalance != 8020 || bankBalance != 1000 || revenueBalance != 20 {
		t.Fatalf("platform balances transit/bank/revenue = %d/%d/%d, want 8020/1000/20", transitBalance, bankBalance, revenueBalance)
	}
	if _, err := s.ConfirmPayout(ctx, lg, adapter, "t1", orderID, "payer"); err != nil {
		t.Fatalf("repeat confirm: %v", err)
	}
	if bankBalance, _, _, _, _ := lg.GetBalance(ctx, bankID); bankBalance != 1000 {
		t.Fatalf("bank after repeat = %d, want 1000", bankBalance)
	}
}

func TestPayoutDefinitiveFailureRefundsFromTransit(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	orderID, walletID := approvedWithdrawal(t, s, lg, "payout-failed")
	adapter := newFakePayoutAdapter(PayoutResult{Status: PayoutFailed, ErrorCode: "CHANNEL_REJECTED"})
	attempt, err := s.StartPayout(ctx, lg, adapter, "t1", orderID, "bank", "payer")
	if err != nil {
		t.Fatalf("start payout: %v", err)
	}
	if attempt.Status != PayoutFailed || attempt.ErrorCode != "CHANNEL_REJECTED" {
		t.Fatalf("attempt = %+v", attempt)
	}
	if status := queryStatus(t, s, orderID); status != 4 {
		t.Fatalf("status before explicit refund = %d, want 4", status)
	}
	if err := s.FailWithdrawal(ctx, lg, "t1", orderID, "WDR_PAYOUT_FAILED", "channel rejected"); err != nil {
		t.Fatalf("fail withdrawal: %v", err)
	}
	if status := queryStatus(t, s, orderID); status != 7 {
		t.Fatalf("status = %d, want 7", status)
	}
	av, fr, _, _, _ := lg.GetBalance(ctx, walletID)
	if av != 10000 || fr != 0 {
		t.Fatalf("balance = %d/%d, want 10000/0", av, fr)
	}
	transitID, _ := lg.EnsurePlatformAccount(ctx, "t1", "CHANNEL_IN_TRANSIT", "CNY")
	transitBalance, _, _, _, _ := lg.GetBalance(ctx, transitID)
	if transitBalance != 10000 {
		t.Fatalf("transit = %d, want 10000", transitBalance)
	}
	if err := s.FailWithdrawal(ctx, lg, "t1", orderID, "WDR_PAYOUT_FAILED", "retry"); err != nil {
		t.Fatalf("repeat fail: %v", err)
	}
}

func TestPayoutUnknownResultStaysPayingAndCannotRefund(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	orderID, walletID := approvedWithdrawal(t, s, lg, "payout-unknown")
	adapter := newFakePayoutAdapter(PayoutResult{Status: PayoutSucceeded, Reference: "recovered"})
	adapter.acceptBeforeError = true
	adapter.submitErr = errors.New("network timeout")
	if _, err := s.StartPayout(ctx, lg, adapter, "t1", orderID, "bank", "payer"); err == nil {
		t.Fatal("unknown submit must return an error")
	}
	if status := queryStatus(t, s, orderID); status != 4 {
		t.Fatalf("status = %d, want 4", status)
	}
	var attemptStatus int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM payout_attempts WHERE withdrawal_id = $1`, orderID).Scan(&attemptStatus); err != nil {
		t.Fatalf("query attempt: %v", err)
	}
	if attemptStatus != PayoutUnknown {
		t.Fatalf("attempt status = %d, want UNKNOWN", attemptStatus)
	}
	if err := s.FailWithdrawal(ctx, lg, "t1", orderID, "WDR_PAYOUT_FAILED", "unsafe"); err == nil {
		t.Fatal("unknown payout must not be refundable")
	}
	av, fr, _, _, _ := lg.GetBalance(ctx, walletID)
	if av != 9000 || fr != 0 {
		t.Fatalf("balance = %d/%d, want 9000/0", av, fr)
	}

	adapter.submitErr = nil
	adapter.queryResult = adapter.result
	if _, err := s.StartPayout(ctx, lg, adapter, "t1", orderID, "bank", "payer"); err != nil {
		t.Fatalf("retry submit: %v", err)
	}
	if adapter.requests[0].IdempotencyKey != adapter.requests[1].IdempotencyKey {
		t.Fatalf("retry changed idempotency key: %q vs %q", adapter.requests[0].IdempotencyKey, adapter.requests[1].IdempotencyKey)
	}
	if len(adapter.accepted) != 1 {
		t.Fatalf("effective submissions = %d, want 1", len(adapter.accepted))
	}
	if _, err := s.ConfirmPayout(ctx, lg, adapter, "t1", orderID, "payer"); err != nil {
		t.Fatalf("confirm recovered payout: %v", err)
	}
	if status := queryStatus(t, s, orderID); status != 5 {
		t.Fatalf("status = %d, want 5", status)
	}
}

func TestStartPayoutFailedAttemptReturnsRefundableState(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	orderID, _ := approvedWithdrawal(t, s, lg, "payout-refund-crash")
	adapter := newFakePayoutAdapter(PayoutResult{Status: PayoutFailed, ErrorCode: "ACCOUNT_CLOSED"})
	attempt, err := s.StartPayout(ctx, lg, adapter, "t1", orderID, "bank", "payer")
	if err != nil || attempt.Status != PayoutFailed {
		t.Fatalf("first payout attempt=%+v err=%v", attempt, err)
	}
	attempt, err = s.StartPayout(ctx, lg, adapter, "t1", orderID, "bank", "payer")
	if err == nil || attempt.Status != PayoutFailed {
		t.Fatalf("retry attempt=%+v err=%v, want failed refundable attempt", attempt, err)
	}
	if status := queryStatus(t, s, orderID); status != 4 {
		t.Fatalf("status = %d, want 4 before refund", status)
	}
	if err := s.FailWithdrawal(ctx, lg, "t1", orderID, "WDR_PAYOUT_FAILED", attempt.ErrorCode); err != nil {
		t.Fatalf("retry refund: %v", err)
	}
}

func TestStartPayoutCaptureFailureRetriesBeforeChannelSubmission(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	orderID, walletID := approvedWithdrawal(t, s, lg, "payout-capture-crash")
	adapter := newFakePayoutAdapter(PayoutResult{Status: PayoutSucceeded, Reference: "captured"})
	if _, err := s.StartPayout(ctx, brokenLedgerStore(t), adapter, "t1", orderID, "bank", "payer"); err == nil {
		t.Fatal("payout must fail while ledger capture is unavailable")
	}
	if adapter.submitCalls != 0 {
		t.Fatalf("submit calls = %d, want 0", adapter.submitCalls)
	}
	if status := queryStatus(t, s, orderID); status != 4 {
		t.Fatalf("status = %d, want 4", status)
	}
	av, fr, _, _, _ := lg.GetBalance(ctx, walletID)
	if av != 9000 || fr != 1000 {
		t.Fatalf("balance before capture retry = %d/%d, want 9000/1000", av, fr)
	}
	if _, err := s.StartPayout(ctx, lg, adapter, "t1", orderID, "bank", "payer"); err != nil {
		t.Fatalf("retry payout: %v", err)
	}
	if adapter.submitCalls != 1 {
		t.Fatalf("submit calls after retry = %d, want 1", adapter.submitCalls)
	}
	av, fr, _, _, _ = lg.GetBalance(ctx, walletID)
	if av != 9000 || fr != 0 {
		t.Fatalf("balance after capture retry = %d/%d, want 9000/0", av, fr)
	}
}

func TestFailWithdrawalBeforeCaptureReleasesFrozenFunds(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	orderID, walletID := approvedWithdrawal(t, s, lg, "payout-pre-capture-fail")
	adapter := newFakePayoutAdapter(PayoutResult{Status: PayoutSucceeded, Reference: "captured"})
	if _, err := s.StartPayout(ctx, brokenLedgerStore(t), adapter, "t1", orderID, "bank", "payer"); err == nil {
		t.Fatal("capture failure expected")
	}
	if err := s.FailWithdrawal(ctx, lg, "t1", orderID, "WDR_PAYOUT_FAILED", "capture unavailable"); err != nil {
		t.Fatalf("fail before capture: %v", err)
	}
	av, fr, _, _, _ := lg.GetBalance(ctx, walletID)
	if av != 10000 || fr != 0 {
		t.Fatalf("balance = %d/%d, want 10000/0", av, fr)
	}
}

func TestConfirmPayoutDefinitiveQueryFailureRefunds(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	orderID, walletID := approvedWithdrawal(t, s, lg, "payout-query-failed")
	adapter := newFakePayoutAdapter(PayoutResult{Status: PayoutPending})
	if _, err := s.StartPayout(ctx, lg, adapter, "t1", orderID, "bank", "payer"); err != nil {
		t.Fatalf("start payout: %v", err)
	}
	adapter.queryResult = PayoutResult{Status: PayoutFailed, ErrorCode: "CHANNEL_REJECTED"}
	if _, err := s.ConfirmPayout(ctx, lg, adapter, "t1", orderID, "payer"); err != nil {
		t.Fatalf("confirm failed payout: %v", err)
	}
	if status := queryStatus(t, s, orderID); status != 7 {
		t.Fatalf("status = %d, want 7", status)
	}
	av, fr, _, _, _ := lg.GetBalance(ctx, walletID)
	if av != 10000 || fr != 0 {
		t.Fatalf("balance = %d/%d, want 10000/0", av, fr)
	}
}

func TestConfirmPayoutStateFailureRetriesSettlementOnce(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	orderID, _ := approvedWithdrawal(t, s, lg, "payout-settle-crash")
	adapter := newFakePayoutAdapter(PayoutResult{Status: PayoutSucceeded, Reference: "settled"})
	if _, err := s.StartPayout(ctx, lg, adapter, "t1", orderID, "bank", "payer"); err != nil {
		t.Fatalf("start payout: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `
		CREATE FUNCTION fail_paid_status() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'injected paid status failure'; END $$;
		CREATE TRIGGER fail_paid_status BEFORE UPDATE OF status ON withdrawal_orders
		FOR EACH ROW WHEN (NEW.status = 5) EXECUTE FUNCTION fail_paid_status()`); err != nil {
		t.Fatalf("install paid failure trigger: %v", err)
	}
	if _, err := s.ConfirmPayout(ctx, lg, adapter, "t1", orderID, "payer"); err == nil {
		t.Fatal("confirmation must fail when paid state cannot be persisted")
	}
	if status := queryStatus(t, s, orderID); status != 4 {
		t.Fatalf("status after failed confirmation = %d, want 4", status)
	}
	bankID, _ := lg.EnsurePlatformAccount(ctx, "t1", "BANK_SETTLEMENT", "CNY")
	bankBalance, _, _, _, _ := lg.GetBalance(ctx, bankID)
	if bankBalance != 1000 {
		t.Fatalf("bank after first settle = %d, want 1000", bankBalance)
	}
	if _, err := s.pool.Exec(ctx, `DROP TRIGGER fail_paid_status ON withdrawal_orders; DROP FUNCTION fail_paid_status()`); err != nil {
		t.Fatalf("remove paid failure trigger: %v", err)
	}
	if _, err := s.ConfirmPayout(ctx, lg, adapter, "t1", orderID, "payer"); err != nil {
		t.Fatalf("retry confirmation: %v", err)
	}
	if status := queryStatus(t, s, orderID); status != 5 {
		t.Fatalf("status after retry = %d, want 5", status)
	}
	bankBalance, _, _, _, _ = lg.GetBalance(ctx, bankID)
	if bankBalance != 1000 {
		t.Fatalf("bank after retry = %d, want 1000 (settle exactly once)", bankBalance)
	}
}

func TestStartPayoutLocalClaimFailureRetriesExactlyOnce(t *testing.T) {
	s, lg := setupWithdraw(t)
	ctx := context.Background()
	orderID, _ := approvedWithdrawal(t, s, lg, "payout-crash")
	adapter := newFakePayoutAdapter(PayoutResult{Status: PayoutSucceeded, Reference: "once"})
	if _, err := s.pool.Exec(ctx, `
		CREATE FUNCTION fail_payout_status() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'injected status failure'; END $$;
		CREATE TRIGGER fail_payout_status BEFORE UPDATE OF status ON withdrawal_orders
		FOR EACH ROW WHEN (NEW.status = 4) EXECUTE FUNCTION fail_payout_status()`); err != nil {
		t.Fatalf("install failure trigger: %v", err)
	}
	if _, err := s.StartPayout(ctx, lg, adapter, "t1", orderID, "bank", "payer"); err == nil {
		t.Fatal("local 3→4 claim failure must fail payout")
	}
	if adapter.submitCalls != 0 {
		t.Fatalf("submit calls after local failure = %d, want 0", adapter.submitCalls)
	}
	var attempts, captures int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM payout_attempts WHERE withdrawal_id = $1`, orderID).Scan(&attempts); err != nil {
		t.Fatalf("count attempts: %v", err)
	}
	if exists, err := lg.JournalExists(ctx, "withdraw-capture:"+orderID); err != nil {
		t.Fatalf("check capture: %v", err)
	} else if exists {
		captures = 1
	}
	if attempts != 0 || captures != 0 {
		t.Fatalf("attempts/captures = %d/%d, want 0/0", attempts, captures)
	}
	if _, err := s.pool.Exec(ctx, `DROP TRIGGER fail_payout_status ON withdrawal_orders; DROP FUNCTION fail_payout_status()`); err != nil {
		t.Fatalf("remove failure trigger: %v", err)
	}
	for i := 0; i < 2; i++ {
		if _, err := s.StartPayout(ctx, lg, adapter, "t1", orderID, "bank", "payer"); err != nil {
			t.Fatalf("retry %d: %v", i, err)
		}
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM payout_attempts WHERE withdrawal_id = $1`, orderID).Scan(&attempts); err != nil {
		t.Fatalf("count retry attempts: %v", err)
	}
	if attempts != 1 || len(adapter.accepted) != 1 || adapter.submitCalls != 1 {
		t.Fatalf("attempts/effective submits/calls = %d/%d/%d, want 1/1/1", attempts, len(adapter.accepted), adapter.submitCalls)
	}
}
