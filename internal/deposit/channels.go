package deposit

import (
	"context"
	"fmt"
)

// Channel is an enabled deposit channel returned to payment clients.
type Channel struct {
	ID       string
	Code     string
	Name     string
	Type     string
	Currency string
	Status   int16
	FeeBP    int
	MinMinor int64
	MaxMinor int64
}

// ListChannels returns enabled channels for a tenant, optionally filtered by currency.
func (s *Store) ListChannels(ctx context.Context, tenantID, currency string) ([]Channel, error) {
	// Migration 001 has no display-name column; JSON keeps the query compatible
	// while honoring name when a later migration provides it.
	rows, err := s.pool.Query(ctx, `
		SELECT id, code, COALESCE(to_jsonb(payment_channels)->>'name', code),
			type, currency, status, fee_bp, min_minor, max_minor
		FROM payment_channels
		WHERE tenant_id = $1 AND status = 1 AND ($2 = '' OR currency = $2)
		ORDER BY code, id`, tenantID, currency)
	if err != nil {
		return nil, fmt.Errorf("deposit: list channels: %w", err)
	}
	defer rows.Close()

	channels := make([]Channel, 0)
	for rows.Next() {
		var c Channel
		if err := rows.Scan(&c.ID, &c.Code, &c.Name, &c.Type, &c.Currency, &c.Status, &c.FeeBP, &c.MinMinor, &c.MaxMinor); err != nil {
			return nil, fmt.Errorf("deposit: scan channel: %w", err)
		}
		channels = append(channels, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("deposit: list channels: %w", err)
	}
	return channels, nil
}
