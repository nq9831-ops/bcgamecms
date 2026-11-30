package canada28

import (
	"context"
	"testing"
	"time"
)

func TestAdvisoryUnlockContextDetachesCancellationAndKeepsValues(t *testing.T) {
	type contextKey struct{}
	parent, cancelParent := context.WithCancel(context.WithValue(context.Background(), contextKey{}, "request-value"))
	cancelParent()

	unlockCtx, cancel := advisoryUnlockContext(parent)
	if cancel == nil {
		t.Fatal("advisoryUnlockContext returned a nil cancel function")
	}
	defer cancel()

	if err := unlockCtx.Err(); err != nil {
		t.Fatalf("unlock context inherited parent cancellation: %v", err)
	}
	if got := unlockCtx.Value(contextKey{}); got != "request-value" {
		t.Fatalf("unlock context value = %v, want request-value", got)
	}
	deadline, ok := unlockCtx.Deadline()
	if !ok {
		t.Fatal("unlock context has no deadline")
	}
	if remaining := time.Until(deadline); remaining > 5*time.Second {
		t.Fatalf("unlock deadline %s is %s away, more than five seconds", deadline, remaining)
	}
}
