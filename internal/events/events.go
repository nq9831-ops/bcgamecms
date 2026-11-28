// Package events defines domain-event contracts and a transactional outbox.
package events

import (
	"context"
	"time"
)

// Domain event topics shared by producers and notification subscribers.
const (
	DepositCredited   = "deposit.credited"
	WithdrawalSettled = "withdrawal.settled"
	KYCApproved       = "kyc.approved"
	BetSettled        = "bet.settled"
)

// Event is an immutable domain fact. Payload must be a JSON object; user_id and
// locale are optional notification-routing fields understood by internal/notify.
type Event struct {
	TenantID, Topic string
	Key             string
	Payload         []byte
	OccurredAt      time.Time
}

// Publisher records events for asynchronous delivery.
type Publisher interface {
	Publish(ctx context.Context, evt Event) error
}
