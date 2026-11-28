package withdraw

import "context"

// SandboxAdapter simulates a payout provider: submissions succeed immediately
// with a deterministic reference, and queries return the same result. It backs
// the default "sandbox" channel so the approve → payout → confirm flow is
// exercisable end-to-end without a real provider SDK.
type SandboxAdapter struct{}

func (SandboxAdapter) Submit(_ context.Context, in PayoutRequest) (PayoutResult, error) {
	return PayoutResult{Status: PayoutSucceeded, Reference: sandboxReference(in)}, nil
}

func (SandboxAdapter) Query(_ context.Context, in PayoutRequest) (PayoutResult, error) {
	return PayoutResult{Status: PayoutSucceeded, Reference: sandboxReference(in)}, nil
}

func sandboxReference(in PayoutRequest) string {
	return "sandbox:" + in.IdempotencyKey
}
