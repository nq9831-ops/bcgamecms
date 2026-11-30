package vip

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

var (
	ErrNotFound        = errors.New("vip: not found")
	ErrInvalidArgument = errors.New("vip: invalid argument")
)

// Tier is a VIP level's turnover threshold and benefits.
type Tier struct {
	Level            int16
	Name             string
	MinTurnoverMinor int64
	RebateBP         int16
	Benefits         json.RawMessage
}

// GetMember returns the caller tenant's VIP membership for userID.
func (s *Store) GetMember(ctx context.Context, userID string) (Member, error) {
	return s.GetMemberForTenant(ctx, s.tenantID, userID)
}

func (s *Store) GetMemberForTenant(ctx context.Context, tenantID, userID string) (Member, error) {
	if userID == "" {
		return Member{}, fmt.Errorf("%w: user is required", ErrInvalidArgument)
	}
	var member Member
	err := s.pool.QueryRow(ctx, `
		SELECT user_id,level,turnover_minor,currency FROM vip_members
		WHERE tenant_id=$1 AND user_id=$2`, tenantID, userID).
		Scan(&member.UserID, &member.Level, &member.TurnoverMinor, &member.Currency)
	if errors.Is(err, pgx.ErrNoRows) {
		return Member{}, fmt.Errorf("%w: member %s", ErrNotFound, userID)
	}
	if err != nil {
		return Member{}, fmt.Errorf("vip: get member: %w", err)
	}
	return member, nil
}

// ListTiers returns the caller tenant's tiers in ascending level order.
func (s *Store) ListTiers(ctx context.Context) ([]Tier, error) {
	return s.ListTiersForTenant(ctx, s.tenantID)
}

func (s *Store) ListTiersForTenant(ctx context.Context, tenantID string) ([]Tier, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT level,name,min_turnover_minor,rebate_bp,benefits FROM vip_tiers
		WHERE tenant_id=$1 ORDER BY level`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("vip: list tiers: %w", err)
	}
	defer rows.Close()
	tiers := make([]Tier, 0)
	for rows.Next() {
		var tier Tier
		if err := rows.Scan(&tier.Level, &tier.Name, &tier.MinTurnoverMinor, &tier.RebateBP, &tier.Benefits); err != nil {
			return nil, fmt.Errorf("vip: scan tier: %w", err)
		}
		tiers = append(tiers, tier)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("vip: iterate tiers: %w", err)
	}
	return tiers, nil
}
