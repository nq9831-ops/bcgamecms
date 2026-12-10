package support

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"
)

func decidedDispute(t *testing.T, store *DisputeStore) Dispute {
	t.Helper()
	ctx := context.Background()
	dispute, err := store.Accept(ctx, acceptance("bet", time.Now()))
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	if _, err := store.Decide(ctx, DisputeDecisionRequest{
		TenantID: "t1", DisputeID: dispute.ID, Decision: DecisionReject,
		Reason: "原始裁决", Actor: "agent-1",
	}); err != nil {
		t.Fatalf("decide: %v", err)
	}
	return dispute
}

func TestAppealIsOnceAndSecondAppealRejected(t *testing.T) {
	store, pool, _ := setupDisputeEnv(t, DisputeDeps{})
	ctx := context.Background()
	dispute := decidedDispute(t, store)
	appeal, err := store.RequestAppeal(ctx, DisputeAppealRequest{
		TenantID: "t1", DisputeID: dispute.ID, UserID: "u1", Reason: "新证据出现",
	})
	if err != nil {
		t.Fatalf("first appeal: %v", err)
	}
	if appeal.Status != AppealPending {
		t.Fatalf("appeal must be pending: %+v", appeal)
	}
	_, err = store.RequestAppeal(ctx, DisputeAppealRequest{
		TenantID: "t1", DisputeID: dispute.ID, UserID: "u1", Reason: "再来一次",
	})
	if !errors.Is(err, ErrSecondAppeal) {
		t.Fatalf("second appeal must be rejected, got %v", err)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM cs_dispute_appeals WHERE dispute_id=$1`, dispute.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("expected exactly one appeal, got %d (%v)", count, err)
	}
}

func TestAppealReviewRequiresOtherReviewerAndReasonForUphold(t *testing.T) {
	store, pool, _ := setupDisputeEnv(t, DisputeDeps{})
	ctx := context.Background()
	dispute := decidedDispute(t, store)
	appeal, err := store.RequestAppeal(ctx, DisputeAppealRequest{
		TenantID: "t1", DisputeID: dispute.ID, UserID: "u1", Reason: "请求复核",
	})
	if err != nil {
		t.Fatalf("appeal: %v", err)
	}
	if _, err := store.ReviewAppeal(ctx, AppealReviewRequest{
		TenantID: "t1", AppealID: appeal.ID, ReviewerID: "agent-1",
		Outcome: AppealOutcomeUpheld, Note: "复核说明",
	}); !errors.Is(err, ErrAppealReviewer) {
		t.Fatalf("original handler must not review own appeal, got %v", err)
	}
	if _, err := store.ReviewAppeal(ctx, AppealReviewRequest{
		TenantID: "t1", AppealID: appeal.ID, ReviewerID: "supervisor-1",
		Outcome: AppealOutcomeUpheld, Note: "  ",
	}); !errors.Is(err, ErrAppealNoteRequired) {
		t.Fatalf("uphold requires explanation, got %v", err)
	}
	reviewed, err := store.ReviewAppeal(ctx, AppealReviewRequest{
		TenantID: "t1", AppealID: appeal.ID, ReviewerID: "supervisor-1",
		Outcome: AppealOutcomeUpheld, Note: "复核后证据仍不足，维持原判",
	})
	if err != nil {
		t.Fatalf("review: %v", err)
	}
	if reviewed.Status != AppealUpheld || reviewed.ReviewNote == "" {
		t.Fatalf("review not persisted: %+v", reviewed)
	}
	var body string
	if err := pool.QueryRow(ctx, `SELECT body FROM ticket_messages WHERE ticket_id=$1 AND is_internal=true ORDER BY id DESC LIMIT 1`,
		dispute.TicketID).Scan(&body); err != nil {
		t.Fatalf("review note must be written to ticket: %v", err)
	}
	if !bytes.Contains([]byte(body), []byte("维持原判")) {
		t.Fatalf("ticket missing uphold explanation: %q", body)
	}
}

func TestAppealReplayCannotChangeDecisionTwice(t *testing.T) {
	store, _, _ := setupDisputeEnv(t, DisputeDeps{})
	ctx := context.Background()
	dispute := decidedDispute(t, store)
	appeal, err := store.RequestAppeal(ctx, DisputeAppealRequest{
		TenantID: "t1", DisputeID: dispute.ID, UserID: "u1", Reason: "复核",
	})
	if err != nil {
		t.Fatalf("appeal: %v", err)
	}
	if _, err := store.ReviewAppeal(ctx, AppealReviewRequest{
		TenantID: "t1", AppealID: appeal.ID, ReviewerID: "supervisor-1",
		Outcome: AppealOutcomeOverturned, Note: "证据充分，改判",
	}); err != nil {
		t.Fatalf("review: %v", err)
	}
	if _, err := store.ReviewAppeal(ctx, AppealReviewRequest{
		TenantID: "t1", AppealID: appeal.ID, ReviewerID: "supervisor-2",
		Outcome: AppealOutcomeUpheld, Note: "再次改判",
	}); !errors.Is(err, ErrAppealAlreadyReviewed) {
		t.Fatalf("second review must be rejected, got %v", err)
	}
}
