package risk

import (
	"context"
	"fmt"
	"strings"
)

// Action is the severity of a risk decision.
type Action int16

const (
	Allow  Action = 1
	Review Action = 2
	Deny   Action = 3
)

// Request is the business operation submitted for risk evaluation.
type Request struct {
	TenantID    string
	UserID      string
	IP          string
	DeviceID    string
	Scene       string
	AmountMinor int64
	Currency    string
}

// Decision is the risk outcome returned to the calling domain.
type Decision struct {
	Action  Action
	Score   int
	RuleIDs []int64
}

// Engine evaluates requests without changing business-domain state.
type Engine interface {
	Evaluate(ctx context.Context, req Request) (Decision, error)
}

func validateRequest(req Request) error {
	if strings.TrimSpace(req.TenantID) == "" {
		return fmt.Errorf("risk: tenant_id is required")
	}
	if strings.TrimSpace(req.UserID) == "" {
		return fmt.Errorf("risk: user_id is required")
	}
	if strings.TrimSpace(req.Currency) == "" {
		return fmt.Errorf("risk: currency is required")
	}
	if req.AmountMinor <= 0 {
		return fmt.Errorf("risk: amount_minor must be positive")
	}
	switch req.Scene {
	case "deposit", "withdraw", "bet":
		return nil
	default:
		return fmt.Errorf("risk: unsupported scene %q", req.Scene)
	}
}
