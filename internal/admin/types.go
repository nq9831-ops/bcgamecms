package admin

import (
	"time"
)

type depositItem struct {
	ID            string    `json:"id"`
	TenantID      string    `json:"tenant_id"`
	UserID        string    `json:"user_id"`
	AmountMinor   int64     `json:"amount_minor"`
	CreditedMinor *int64    `json:"credited_minor"`
	Currency      string    `json:"currency"`
	Status        int16     `json:"status"`
	CreatedAt     time.Time `json:"created_at"`
}

type withdrawalItem struct {
	ID          string    `json:"id"`
	TenantID    string    `json:"tenant_id"`
	UserID      string    `json:"user_id"`
	AmountMinor int64     `json:"amount_minor"`
	FeeMinor    int64     `json:"fee_minor"`
	Currency    string    `json:"currency"`
	Status      int16     `json:"status"`
	CreatedAt   time.Time `json:"created_at"`
}

type betItem struct {
	ID               string    `json:"id"`
	TenantID         string    `json:"tenant_id"`
	UserID           string    `json:"user_id"`
	GameID           string    `json:"game_id"`
	TotalStakeMinor  int64     `json:"total_stake_minor"`
	TotalPayoutMinor *int64    `json:"total_payout_minor"`
	Status           int16     `json:"status"`
	PlacedAt         time.Time `json:"placed_at"`
}

type diffItem struct {
	ID        int64     `json:"id"`
	TenantID  string    `json:"tenant_id"`
	OrderID   *string   `json:"order_id"`
	UserID    *string   `json:"user_id"`
	Type      int16     `json:"type"`
	Status    int16     `json:"status"`
	DiffMinor int64     `json:"diff_minor"`
	Currency  *string   `json:"currency"`
	CreatedAt time.Time `json:"created_at"`
}

type userItem struct {
	ID           string    `json:"id"`
	TenantID     string    `json:"tenant_id"`
	Username     *string   `json:"username"`
	Status       int16     `json:"status"`
	KYCLevel     int16     `json:"kyc_level"`
	VIPLevel     int16     `json:"vip_level"`
	Country      *string   `json:"country"`
	Currency     string    `json:"currency"`
	RegisteredAt time.Time `json:"registered_at"`
	CreatedAt    time.Time `json:"created_at"`
}

type listResponse[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor"`
}
