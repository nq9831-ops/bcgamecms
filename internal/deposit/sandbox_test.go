package deposit

import (
	"context"
	"errors"
	"testing"
)

func TestSandboxAdapterDeterministicStatesAndOrderAmount(t *testing.T) {
	amounts := map[string]int64{"sandbox-order-1": 1234}
	adapter := NewSandboxAdapter("sandbox", func(ctx context.Context, orderID string) (int64, error) {
		return amounts[orderID], nil
	})
	tests := []struct {
		orderID string
		want    QueryResult
	}{
		{orderID: "sandbox-order-0", want: QueryResult{State: ChannelOrderPending}},
		{orderID: "sandbox-order-1", want: QueryResult{
			State: ChannelOrderPaid, ChannelOrderID: "sandbox:sandbox-order-1", PaidMinor: 1234,
		}},
		{orderID: "sandbox-order-5", want: QueryResult{State: ChannelOrderFailed}},
	}
	for _, tt := range tests {
		t.Run(tt.orderID, func(t *testing.T) {
			for i := 0; i < 3; i++ {
				got, err := adapter.QueryOrder(context.Background(), "sandbox", tt.orderID)
				if err != nil {
					t.Fatalf("query %d: %v", i, err)
				}
				if got != tt.want {
					t.Fatalf("query %d = %+v, want %+v", i, got, tt.want)
				}
			}
		})
	}
}

func TestSandboxAdapterRejectsInvalidQuery(t *testing.T) {
	lookupErr := errors.New("amount lookup failed")
	adapter := NewSandboxAdapter("sandbox", func(context.Context, string) (int64, error) {
		return 0, lookupErr
	})
	if _, err := adapter.QueryOrder(context.Background(), "other", "sandbox-order-1"); err == nil {
		t.Fatal("query with a different channel id must fail")
	}
	if _, err := adapter.QueryOrder(context.Background(), "sandbox", ""); err == nil {
		t.Fatal("query with an empty order id must fail")
	}
	if got, err := adapter.QueryOrder(context.Background(), "sandbox", "sandbox-order-1"); !errors.Is(err, lookupErr) || got != (QueryResult{}) {
		t.Fatalf("resolver failure = %+v, %v; want zero result and wrapped lookup error", got, err)
	}
	withoutResolver := NewSandboxAdapter("sandbox", nil)
	if got, err := withoutResolver.QueryOrder(context.Background(), "sandbox", "sandbox-order-1"); err == nil || got != (QueryResult{}) {
		t.Fatalf("missing resolver = %+v, %v; want zero result and error", got, err)
	}
}
