package deposit

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
)

// SandboxAdapter provides deterministic channel responses for local integration
// and tests. It must not be registered for a production channel.
type SandboxAdapter struct {
	channelID     string
	resolveAmount func(context.Context, string) (int64, error)
}

// NewSandboxAdapter builds a sandbox adapter for channelID. For paid orders,
// resolveAmount supplies the order amount so sweep accounting remains realistic.
func NewSandboxAdapter(channelID string, resolveAmount func(context.Context, string) (int64, error)) *SandboxAdapter {
	return &SandboxAdapter{channelID: strings.TrimSpace(channelID), resolveAmount: resolveAmount}
}

func (a *SandboxAdapter) QueryOrder(ctx context.Context, channelID, orderID string) (QueryResult, error) {
	if channelID != a.channelID {
		return QueryResult{}, fmt.Errorf("deposit: sandbox adapter registered for %q, not %q", a.channelID, channelID)
	}
	if strings.TrimSpace(orderID) == "" {
		return QueryResult{}, errors.New("deposit: order id is required")
	}
	if err := ctx.Err(); err != nil {
		return QueryResult{}, err
	}

	// Hashing the order id keeps every retry deterministic across processes.
	// The first byte modulo three gives an even pending/paid/failed split.
	switch sha256.Sum256([]byte(orderID))[0] % 3 {
	case 0:
		return QueryResult{State: ChannelOrderPending}, nil
	case 1:
		if a.resolveAmount == nil {
			return QueryResult{}, errors.New("deposit: sandbox order amount resolver is required for paid orders")
		}
		amount, err := a.resolveAmount(ctx, orderID)
		if err != nil {
			return QueryResult{}, fmt.Errorf("deposit: resolve sandbox order amount: %w", err)
		}
		if amount <= 0 {
			return QueryResult{}, errors.New("deposit: sandbox order amount must be positive")
		}
		return QueryResult{
			State: ChannelOrderPaid, ChannelOrderID: "sandbox:" + orderID, PaidMinor: amount,
		}, nil
	default:
		return QueryResult{State: ChannelOrderFailed}, nil
	}
}
