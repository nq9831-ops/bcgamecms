package withdraw

import (
	"context"
	"testing"
)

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
