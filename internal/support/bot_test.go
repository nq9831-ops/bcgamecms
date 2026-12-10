package support

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type fakeBotData struct {
	calls []string
}

func (f *fakeBotData) GetBalance(_ context.Context, tenantID, userID string) (int64, string, error) {
	f.calls = append(f.calls, "balance:"+tenantID+":"+userID)
	if userID != "user-1" {
		return 0, "", ErrForbidden
	}
	return 12345, "CNY", nil
}

func (f *fakeBotData) GetOrderStatus(_ context.Context, _, userID, orderID string) (string, error) {
	f.calls = append(f.calls, "order:"+userID+":"+orderID)
	if userID != "user-1" {
		return "", ErrForbidden
	}
	return "paid", nil
}

func (f *fakeBotData) GetBetStatus(_ context.Context, _, userID, betID string) (string, error) {
	f.calls = append(f.calls, "bet:"+userID+":"+betID)
	if userID != "user-1" {
		return "", ErrForbidden
	}
	return "settled", nil
}

type fakeAgentAvailability struct {
	agentID string
}

func (f *fakeAgentAvailability) Available(_ context.Context, _, _ string) (string, bool, error) {
	return f.agentID, f.agentID != "", nil
}

func TestBotReadOnlyQueriesRejectCrossUserAndUnknownKind(t *testing.T) {
	env := setupW61(t)
	data := &fakeBotData{}
	service, err := NewUserService(env.pool, env.schema, env.config, WithBotData(data), WithAgentAvailability(&fakeAgentAvailability{agentID: "agent-1"}))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	result, err := service.BotQuery(ctx, "tenant-a", "user-1", "balance", "")
	if err != nil || result.Minor != 12345 || result.Currency != "CNY" {
		t.Fatalf("balance = %+v err=%v", result, err)
	}
	if _, err := service.BotQuery(ctx, "tenant-a", "user-2", "balance", ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("cross-user balance err=%v, want ErrForbidden", err)
	}
	if _, err := service.BotQuery(ctx, "tenant-a", "user-1", "withdraw", ""); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("unknown kind err=%v, want ErrInvalidInput", err)
	}
}

func TestBotHandoffToAgentOrOfflineTicket(t *testing.T) {
	env := setupW61(t)
	service, err := NewUserService(env.pool, env.schema, env.config,
		WithBotData(&fakeBotData{}), WithAgentAvailability(&fakeAgentAvailability{agentID: "agent-1"}))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	handoff, err := service.TransferToHuman(ctx, "tenant-a", "user-1", "fund", "提现不到账")
	if err != nil || handoff.AgentID != "agent-1" || handoff.TicketID != "" {
		t.Fatalf("handoff = %+v err=%v", handoff, err)
	}

	offline, err := NewUserService(env.pool, env.schema, env.config,
		WithBotData(&fakeBotData{}), WithAgentAvailability(&fakeAgentAvailability{}))
	if err != nil {
		t.Fatal(err)
	}
	fallback, err := offline.TransferToHuman(ctx, "tenant-a", "user-1", "fund", "账户被锁定")
	if err != nil || fallback.TicketID == "" {
		t.Fatalf("offline handoff = %+v err=%v", fallback, err)
	}
	detail, err := offline.GetUserTicket(ctx, "tenant-a", "user-1", fallback.TicketID)
	if err != nil || !strings.Contains(detail.Description, "账户被锁定") {
		t.Fatalf("offline ticket context = %+v err=%v", detail, err)
	}
}
