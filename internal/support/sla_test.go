package support

import (
	"context"
	"testing"
	"time"
)

func TestWorkCalendarAddsBusinessMinutes(t *testing.T) {
	calendar := WorkCalendar{
		Location:  time.UTC,
		WorkStart: 9 * 60,
		WorkEnd:   18 * 60,
		Workdays: map[time.Weekday]bool{
			time.Monday: true, time.Tuesday: true, time.Wednesday: true,
			time.Thursday: true, time.Friday: true,
		},
	}
	friday := time.Date(2026, 12, 11, 17, 30, 0, 0, time.UTC)
	got := calendar.AddBusinessMinutes(friday, 60)
	want := time.Date(2026, 12, 14, 9, 30, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("business deadline = %s, want %s", got, want)
	}
	calendar.Holidays = map[string]bool{"2026-12-14": true}
	got = calendar.AddBusinessMinutes(friday, 60)
	want = time.Date(2026, 12, 15, 9, 30, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("holiday deadline = %s, want %s", got, want)
	}
}

func TestSLADeadlinesBreachEscalationAndFirstResponse(t *testing.T) {
	env := setupW61(t)
	notifier := &recordingNotifier{}
	service, err := NewUserService(env.pool, env.schema, env.config, WithNotifier(notifier))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	created, err := service.CreateTicket(ctx, "tenant-a", "user-1", TicketInput{
		Type: "deposit", Priority: 0, Subject: "资金安全", Description: "P0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.SLAFirstResponseAt == nil || created.SLAResolveAt == nil {
		t.Fatalf("SLA deadlines missing: %+v", created)
	}
	if err := service.MarkFirstResponse(ctx, "tenant-a", "agent-1", created.ID); err != nil {
		t.Fatal(err)
	}
	detail, err := service.GetUserTicket(ctx, "tenant-a", "user-1", created.ID)
	if err != nil || detail.FirstResponseAt == nil {
		t.Fatalf("first response missing: %+v err=%v", detail, err)
	}

	past := time.Now().UTC().Add(-time.Hour)
	if _, err := env.pool.Exec(ctx, `UPDATE tickets SET sla_first_response_at=$1, first_response_at=NULL WHERE tenant_id=$2 AND id=$3`,
		past, "tenant-a", created.ID); err != nil {
		t.Fatal(err)
	}
	breaches, err := service.ListSLABreaches(ctx, time.Now().UTC())
	if err != nil || len(breaches) != 1 || breaches[0].TicketID != created.ID || breaches[0].Kind != "first_response" {
		t.Fatalf("breaches=%+v err=%v", breaches, err)
	}
	escalated, err := service.EscalateSLABreaches(ctx, time.Now().UTC())
	if err != nil || len(escalated) != 1 {
		t.Fatalf("escalate breaches=%+v err=%v", escalated, err)
	}
	var level int
	if err := env.pool.QueryRow(ctx, `SELECT escalation_level FROM ticket_sla_state WHERE tenant_id=$1 AND ticket_id=$2`,
		"tenant-a", created.ID).Scan(&level); err != nil || level != 1 {
		t.Fatalf("escalation level=%d err=%v", level, err)
	}
	if len(notifier.topics) == 0 || notifier.topics[len(notifier.topics)-1] != "sla_breach" {
		t.Fatalf("SLA breach notice missing: %v", notifier.topics)
	}
	again, err := service.EscalateSLABreaches(ctx, time.Now().UTC())
	if err != nil || len(again) != 0 {
		t.Fatalf("duplicate escalation: %+v err=%v", again, err)
	}
}
