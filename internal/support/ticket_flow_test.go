package support

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"bcgame/internal/api"
)

func TestAllowedTransitionExtendedToSevenStates(t *testing.T) {
	legal := [][2]int{
		{StatusOpen, StatusInProgress}, {StatusOpen, StatusPendingUser},
		{StatusOpen, StatusResolved}, {StatusOpen, StatusEscalated},
		{StatusInProgress, StatusPendingUser}, {StatusInProgress, StatusResolved},
		{StatusInProgress, StatusClosed}, {StatusInProgress, StatusEscalated},
		{StatusPendingUser, StatusInProgress}, {StatusPendingUser, StatusResolved},
		{StatusPendingUser, StatusClosed}, {StatusPendingUser, StatusEscalated},
		{StatusResolved, StatusClosed}, {StatusResolved, StatusReopened},
		{StatusClosed, StatusReopened},
		{StatusEscalated, StatusInProgress}, {StatusEscalated, StatusPendingUser},
		{StatusEscalated, StatusResolved}, {StatusEscalated, StatusClosed},
		{StatusReopened, StatusInProgress}, {StatusReopened, StatusPendingUser},
		{StatusReopened, StatusResolved}, {StatusReopened, StatusClosed},
	}
	for _, tr := range legal {
		if !allowedTransition(tr[0], tr[1]) {
			t.Errorf("legal transition %d -> %d rejected", tr[0], tr[1])
		}
	}
	illegal := [][2]int{
		{StatusOpen, StatusOpen}, {StatusOpen, StatusReopened},
		{StatusInProgress, StatusOpen}, {StatusInProgress, StatusInProgress},
		{StatusPendingUser, StatusOpen}, {StatusResolved, StatusOpen},
		{StatusResolved, StatusInProgress}, {StatusClosed, StatusOpen},
		{StatusClosed, StatusInProgress}, {StatusEscalated, StatusOpen},
		{StatusEscalated, StatusReopened}, {StatusReopened, StatusOpen},
	}
	for _, tr := range illegal {
		if allowedTransition(tr[0], tr[1]) {
			t.Errorf("illegal transition %d -> %d accepted", tr[0], tr[1])
		}
	}
}

func TestUserTicketRoutesUseContextIdentityAndDowngradeP0(t *testing.T) {
	env := setupW61(t)
	identity := api.Identity{TenantID: "tenant-a", UserID: "user-1"}
	body := w61ValidCreate()
	body["priority"] = 0
	created := w61CreateUserTicket(t, env, identity, body)
	if created.TenantID != "tenant-a" || created.UserID != "user-1" {
		t.Fatalf("identity spoof not prevented: %+v", created)
	}
	if created.Priority != 1 || !created.PriorityDowngraded || created.Notice == "" {
		t.Fatalf("P0 must be downgraded to P1 with notice: %+v", created)
	}
	if created.Status != StatusOpen {
		t.Fatalf("new ticket status = %d", created.Status)
	}

	otherBody := w61ValidCreate()
	otherBody["subject"] = "other user ticket"
	w61CreateUserTicket(t, env, api.Identity{TenantID: "tenant-a", UserID: "user-2"}, otherBody)
	page := w61Decode[struct {
		Items []w61Ticket `json:"items"`
	}](t, w61Request(t, env, identity, http.MethodGet, "/v1/support/tickets?user_id=user-2", nil))
	if len(page.Items) != 1 || page.Items[0].UserID != "user-1" {
		t.Fatalf("query-param user_id must be ignored: %+v", page)
	}

	rec := w61Request(t, env, api.Identity{}, http.MethodGet, "/v1/support/tickets", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing identity: %d %s", rec.Code, rec.Body.String())
	}
	rec = w61Request(t, env, identity, http.MethodGet, "/v1/support/tickets/"+created.ID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("detail: %d %s", rec.Code, rec.Body.String())
	}
	rec = w61Request(t, env, api.Identity{TenantID: "tenant-a", UserID: "user-2"}, http.MethodGet, "/v1/support/tickets/"+created.ID, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("cross-user detail must be hidden: %d %s", rec.Code, rec.Body.String())
	}
}

func TestUserTicketMessagesHideInternalNotes(t *testing.T) {
	env := setupW61(t)
	identity := api.Identity{TenantID: "tenant-a", UserID: "user-1"}
	created := w61CreateUserTicket(t, env, identity, w61ValidCreate())
	ctx := context.Background()
	if err := env.service.AppendInternalNote(ctx, identity.TenantID, "agent-1", created.ID, "internal only"); err != nil {
		t.Fatal(err)
	}
	rec := w61Request(t, env, identity, http.MethodGet, "/v1/support/tickets/"+created.ID, nil)
	detail := w61Decode[w61Ticket](t, rec)
	if len(detail.Messages) != 0 {
		t.Fatalf("internal note leaked to user: %+v", detail.Messages)
	}
	rec = w61Request(t, env, identity, http.MethodPost, "/v1/support/tickets/"+created.ID+"/messages", map[string]any{
		"body": "用户补充", "is_internal": true, "sender_type": 4, "sender_id": "spoof",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("append user message: %d %s", rec.Code, rec.Body.String())
	}
	detail = w61Decode[w61Ticket](t, w61Request(t, env, identity, http.MethodGet, "/v1/support/tickets/"+created.ID, nil))
	if len(detail.Messages) != 1 || detail.Messages[0].IsInternal || detail.Messages[0].SenderID == nil || *detail.Messages[0].SenderID != "user-1" {
		t.Fatalf("user message projection: %+v", detail.Messages)
	}
}

func TestReopenBoundaryAndAutoClosePending(t *testing.T) {
	env := setupW61(t)
	identity := api.Identity{TenantID: "tenant-a", UserID: "user-1"}
	ctx := context.Background()
	boundary := w61CreateUserTicket(t, env, identity, w61ValidCreate())
	if _, err := env.service.ChangeStatus(ctx, identity.TenantID, "agent-1", boundary.ID, StatusResolved); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.ChangeStatus(ctx, identity.TenantID, "agent-1", boundary.ID, StatusClosed); err != nil {
		t.Fatal(err)
	}
	sevenDaysAgo := time.Now().UTC().Add(-7 * 24 * time.Hour)
	if _, err := env.pool.Exec(ctx, `UPDATE tickets SET closed_at = $1 WHERE tenant_id = $2 AND id = $3`, sevenDaysAgo, identity.TenantID, boundary.ID); err != nil {
		t.Fatal(err)
	}
	reopened, err := env.service.ReopenTicket(ctx, identity.TenantID, identity.UserID, boundary.ID)
	if err != nil || reopened.Status != StatusReopened || reopened.ReopenedAt == nil {
		t.Fatalf("reopen at 7d boundary: %+v err=%v", reopened, err)
	}

	expired := w61CreateUserTicket(t, env, identity, w61ValidCreate())
	if _, err := env.service.ChangeStatus(ctx, identity.TenantID, "agent-1", expired.ID, StatusResolved); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.ChangeStatus(ctx, identity.TenantID, "agent-1", expired.ID, StatusClosed); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE tickets SET closed_at = $1 WHERE tenant_id = $2 AND id = $3`,
		time.Now().UTC().Add(-7*24*time.Hour-time.Minute), identity.TenantID, expired.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.ReopenTicket(ctx, identity.TenantID, identity.UserID, expired.ID); !errors.Is(err, ErrReopenExpired) {
		t.Fatalf("expired reopen err = %v, want ErrReopenExpired", err)
	}

	pending := w61CreateUserTicket(t, env, identity, w61ValidCreate())
	if _, err := env.service.ChangeStatus(ctx, identity.TenantID, "agent-1", pending.ID, StatusPendingUser); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE tickets SET updated_at = $1 WHERE tenant_id = $2 AND id = $3`,
		time.Now().UTC().Add(-4*24*time.Hour), identity.TenantID, pending.ID); err != nil {
		t.Fatal(err)
	}
	closedIDs, err := env.service.AutoClosePending(ctx, time.Now().UTC())
	if err != nil || len(closedIDs) != 1 || closedIDs[0] != pending.ID {
		t.Fatalf("auto close = %v err=%v", closedIDs, err)
	}
	detail, err := env.service.GetUserTicket(ctx, identity.TenantID, identity.UserID, pending.ID)
	if err != nil || detail.Status != StatusClosed || detail.ClosedAt == nil {
		t.Fatalf("auto-closed ticket = %+v err=%v", detail, err)
	}
	var events int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM ticket_events WHERE tenant_id=$1 AND ticket_id=$2 AND event_type='auto_close'`,
		identity.TenantID, pending.ID).Scan(&events); err != nil || events != 1 {
		t.Fatalf("auto_close event count=%d err=%v", events, err)
	}
}

func TestSatisfactionLowScoreCreatesFollowup(t *testing.T) {
	env := setupW61(t)
	notifier := &recordingNotifier{}
	service, err := NewUserService(env.pool, env.schema, env.config, WithNotifier(notifier))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	created, err := service.CreateTicket(ctx, "tenant-a", "user-1", TicketInput{
		Type: "deposit", Priority: PriorityP2, Subject: "充值", Description: "未到账",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ChangeStatus(ctx, "tenant-a", "agent-1", created.ID, StatusResolved); err != nil {
		t.Fatal(err)
	}
	if err := service.RateTicket(ctx, "tenant-a", "user-1", created.ID, 2, "太慢"); err != nil {
		t.Fatal(err)
	}
	detail, err := service.GetUserTicket(ctx, "tenant-a", "user-1", created.ID)
	if err != nil || detail.Satisfaction == nil || *detail.Satisfaction != 2 {
		t.Fatalf("satisfaction = %+v err=%v", detail.Satisfaction, err)
	}
	var followups int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM ticket_followups WHERE tenant_id=$1 AND ticket_id=$2 AND score=2`,
		"tenant-a", created.ID).Scan(&followups); err != nil || followups != 1 {
		t.Fatalf("followups=%d err=%v", followups, err)
	}
	if len(notifier.topics) == 0 || notifier.topics[len(notifier.topics)-1] != "low_satisfaction" {
		t.Fatalf("low score notice missing: %v", notifier.topics)
	}
}

type recordingNotifier struct {
	topics []string
}

func (n *recordingNotifier) Notify(_ context.Context, notice TicketNotice) error {
	n.topics = append(n.topics, notice.Topic)
	return nil
}

func TestEscalateAttachAndLifecycleEvents(t *testing.T) {
	env := setupW61(t)
	notifier := &recordingNotifier{}
	service, err := NewUserService(env.pool, env.schema, env.config, WithNotifier(notifier))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tenant := "tenant-a"
	created, err := service.CreateTicket(ctx, tenant, "user-1", TicketInput{
		Type: "withdrawal", Priority: 1, Subject: "提现失败", Description: "资金安全",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.AssignTicket(ctx, tenant, "agent-1", created.ID, "agent-2", "fund"); err != nil {
		t.Fatal(err)
	}
	if err := service.EscalateTicket(ctx, tenant, "agent-2", created.ID, 1, "需要资金组复核"); err != nil {
		t.Fatal(err)
	}
	if err := service.AttachRelated(ctx, tenant, "agent-2", created.ID, "withdrawal", "w-1"); err != nil {
		t.Fatal(err)
	}
	if err := service.DetachRelated(ctx, tenant, "agent-2", created.ID); err != nil {
		t.Fatal(err)
	}
	detail, err := service.GetUserTicket(ctx, tenant, "user-1", created.ID)
	if err != nil || detail.RelatedType != "" || detail.RelatedID != "" {
		t.Fatalf("detach failed: %+v err=%v", detail, err)
	}
	var eventTypes []string
	rows, err := env.pool.Query(ctx, `SELECT event_type FROM ticket_events WHERE tenant_id=$1 AND ticket_id=$2 ORDER BY id`, tenant, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatal(err)
		}
		eventTypes = append(eventTypes, value)
	}
	for _, want := range []string{"assign", "escalate", "attach", "detach"} {
		found := false
		for _, got := range eventTypes {
			if got == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing event %q in %v", want, eventTypes)
		}
	}
	if len(notifier.topics) == 0 {
		t.Fatal("escalation must notify")
	}
}
