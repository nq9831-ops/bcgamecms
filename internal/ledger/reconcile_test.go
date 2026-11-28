package ledger

import (
	"context"
	"testing"
)

// seedFundedWallet creates a user wallet and credits it via a balanced journal.
func seedFundedWallet(t *testing.T, s *Store, tenantID, userID, currency string, amount int64) int64 {
	t.Helper()
	ctx := context.Background()
	walletID, err := s.CreateAccount(ctx, tenantID, userID, currency)
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	transitID, err := s.EnsurePlatformAccount(ctx, tenantID, "CHANNEL_IN_TRANSIT", currency)
	if err != nil {
		t.Fatalf("transit account: %v", err)
	}
	if _, err := s.Post(ctx, PostParams{
		TenantID: tenantID, JournalNo: "seed:" + userID, BizType: "adjust", BizRef: userID, Currency: currency,
		OperatorType: 1, OperatorID: "test",
		Entries: []Entry{
			{AccountID: transitID, Bucket: 1, Direction: "D", Amount: amount},
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: amount},
		},
	}); err != nil {
		t.Fatalf("seed balance: %v", err)
	}
	return walletID
}

func TestReconcileUserBalancesClean(t *testing.T) {
	s := setupAccount(t)
	seedFundedWallet(t, s, "t1", "u1", "CNY", 1000)

	diffs, err := s.ReconcileUserBalances(context.Background())
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(diffs) != 0 {
		t.Fatalf("expected no diffs on clean ledger, got %d: %+v", len(diffs), diffs)
	}
}

func TestReconcileUserBalancesDetectsTamper(t *testing.T) {
	s := setupAccount(t)
	ctx := context.Background()
	walletID := seedFundedWallet(t, s, "t1", "u1", "CNY", 1000)

	// Tamper with the balance directly (bypassing the journal).
	if _, err := s.pool.Exec(ctx, `UPDATE account_balances SET available_minor = 9999 WHERE account_id = $1`, walletID); err != nil {
		t.Fatalf("tamper: %v", err)
	}

	diffs, err := s.ReconcileUserBalances(ctx)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(diffs) == 0 {
		t.Fatal("expected a diff after balance tampering")
	}
	found := false
	for _, d := range diffs {
		if d.AccountID == walletID && d.Bucket == 1 {
			found = true
			if d.Expected != 1000 || d.Actual != 9999 {
				t.Fatalf("diff = expected %d actual %d, want 1000/9999", d.Expected, d.Actual)
			}
		}
	}
	if !found {
		t.Fatalf("no diff recorded for wallet %d bucket 1: %+v", walletID, diffs)
	}
}
