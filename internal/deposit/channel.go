package deposit

import "context"

// ChannelOrderState is the authoritative state of a deposit order as reported
// by the payment channel (DEP-024 主动查单：以查单结果为准).
type ChannelOrderState int16

const (
	// ChannelOrderPending means the channel still has the order open.
	ChannelOrderPending ChannelOrderState = 1
	// ChannelOrderPaid means the channel collected the funds.
	ChannelOrderPaid ChannelOrderState = 2
	// ChannelOrderFailed means the channel rejected or expired the order.
	ChannelOrderFailed ChannelOrderState = 3
	// ChannelOrderNotFound means the channel has no record of the order.
	ChannelOrderNotFound ChannelOrderState = 4
)

// QueryResult is the channel's answer to an order query. PaidMinor is the
// amount the channel actually collected, in minor units; a mismatch against
// the platform amount goes through the usual parking + diff-pool flow.
type QueryResult struct {
	State          ChannelOrderState
	ChannelOrderID string
	PaidMinor      int64
}

// Adapter queries a payment channel for the authoritative state of an order.
// Implementations wrap the per-channel SDKs and are registered by channel id;
// the sweep only depends on this interface.
type Adapter interface {
	QueryOrder(ctx context.Context, channelID, orderID string) (QueryResult, error)
}
