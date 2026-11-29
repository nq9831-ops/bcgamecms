package withdraw

import (
	"context"
	"testing"
)

func TestListPayeeVerificationsPageDoesNotSkipOrRepeat(t *testing.T) {
	s, _ := setupWithdraw(t)
	ctx := context.Background()
	for _, account := range []string{"6222000012345678", "6222000012345679", "6222000012345680"} {
		payee, err := s.CreatePayee(ctx, "t1", "u1", "Alice", account, "bank")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.SubmitPayeeVerification(ctx, "t1", "u1", payee.ID); err != nil {
			t.Fatal(err)
		}
	}
	first, next, err := s.ListPayeeVerificationsPage(ctx, "t1", payeeVerificationPending, "", 2)
	if err != nil || len(first) != 2 || next == "" {
		t.Fatalf("first page len=%d next=%q err=%v", len(first), next, err)
	}
	second, next, err := s.ListPayeeVerificationsPage(ctx, "t1", payeeVerificationPending, next, 2)
	if err != nil || len(second) != 1 || next != "" {
		t.Fatalf("second page len=%d next=%q err=%v", len(second), next, err)
	}
	if first[0].ID == second[0].ID || first[1].ID == second[0].ID {
		t.Fatal("pagination repeated a verification")
	}
	if _, _, err := s.ListPayeeVerificationsPage(ctx, "t1", payeeVerificationPending, "bad", 2); err != ErrInvalidPayeeVerificationCursor {
		t.Fatalf("invalid cursor error = %v", err)
	}
}

func TestListPayeeVerificationsFiltersTenantAndStatus(t *testing.T) {
	s, _ := setupWithdraw(t)
	ctx := context.Background()
	payee, err := s.CreatePayee(ctx, "t1", "u1", "Alice", "6222000012345678", "bank")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SubmitPayeeVerification(ctx, "t1", "u1", payee.ID); err != nil {
		t.Fatal(err)
	}
	items, err := s.ListPayeeVerifications(ctx, "t1", payeeVerificationPending, 20)
	if err != nil || len(items) != 1 || items[0].PayeeID != payee.ID || items[0].Status != payeeVerificationPending {
		t.Fatalf("pending verifications=%+v err=%v", items, err)
	}
	items, err = s.ListPayeeVerifications(ctx, "t2", 0, 20)
	if err != nil || items == nil || len(items) != 0 {
		t.Fatalf("foreign tenant verifications=%+v err=%v", items, err)
	}
	items, err = s.ListPayeeVerifications(ctx, "t1", payeeVerificationApproved, 20)
	if err != nil || len(items) != 0 {
		t.Fatalf("approved verifications=%+v err=%v", items, err)
	}
}
