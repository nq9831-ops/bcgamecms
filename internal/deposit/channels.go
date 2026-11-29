package deposit

import (
	"context"
	"fmt"
)

// Channel is an enabled deposit channel returned to payment clients.
type Channel struct {
	ID         string
	Code       string
	Name       string
	Type       string
	Currency   string
	Status     int16
	FeeBP      int
	MinMinor   int64
	MaxMinor   int64
	ETAMinutes int
}

// ListChannels returns enabled channels for a tenant, optionally filtered by currency.
func (s *Store) ListChannels(ctx context.Context, tenantID, currency string) ([]Channel, error) {
	// Migration 001 has no display-name column; JSON keeps the query compatible
	// while honoring name when a later migration provides it.
	rows, err := s.pool.Query(ctx, `
		SELECT p.id, p.code, COALESCE(NULLIF(to_jsonb(p)->>'name', ''), p.code),
			p.type, p.currency, p.status, p.fee_bp, p.min_minor, p.max_minor,
			COALESCE((to_jsonb(p)->>'eta_minutes')::integer, 0)
		FROM payment_channels p
		WHERE p.tenant_id = $1 AND p.status = 1 AND ($2 = '' OR p.currency = $2)
		ORDER BY p.code, p.id`, tenantID, currency)
	if err != nil {
		return nil, fmt.Errorf("deposit: list channels: %w", err)
	}
	defer rows.Close()

	channels := make([]Channel, 0)
	for rows.Next() {
		var c Channel
		if err := rows.Scan(&c.ID, &c.Code, &c.Name, &c.Type, &c.Currency, &c.Status, &c.FeeBP, &c.MinMinor, &c.MaxMinor, &c.ETAMinutes); err != nil {
			return nil, fmt.Errorf("deposit: scan channel: %w", err)
		}
		channels = append(channels, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("deposit: list channels: %w", err)
	}
	return channels, nil
}
