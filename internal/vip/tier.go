package vip

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Member is a user's highest reached VIP level and cumulative turnover.
type Member struct {
	UserID        string
	Level         int16
	TurnoverMinor int64
	Currency      string
}

// EvaluateTier records cumulative turnover and never lowers an achieved level.
// Currency defaults to CNY and must remain unchanged for an existing member.
func (s *Store) EvaluateTier(ctx context.Context, userID string, turnoverMinor int64, currencies ...string) (Member, error) {
	if turnoverMinor < 0 {
		return Member{}, errors.New("vip: turnover must not be negative")
	}
	if len(currencies) > 1 {
		return Member{}, errors.New("vip: at most one member currency is allowed")
	}
	currency := "CNY"
	if len(currencies) == 1 {
		currency = currencies[0]
		if err := validateVIPCurrency(currency); err != nil {
			return Member{}, err
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Member{}, fmt.Errorf("vip: begin tier evaluation: %w", err)
	}
	defer tx.Rollback(ctx)

	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM vip_tiers WHERE tenant_id=$1 AND level=0)`, s.tenantID).Scan(&exists); err != nil {
		return Member{}, fmt.Errorf("vip: check base tier: %w", err)
	}
	if !exists {
		return Member{}, errors.New("vip: base tier is not configured")
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO vip_members (tenant_id,user_id,level,turnover_minor,currency)
		VALUES ($1,$2,0,0,$3) ON CONFLICT (tenant_id,user_id) DO NOTHING`,
		s.tenantID, userID, currency); err != nil {
		return Member{}, fmt.Errorf("vip: ensure member: %w", err)
	}
	member := Member{UserID: userID}
	if err := tx.QueryRow(ctx, `
		SELECT level, turnover_minor, currency FROM vip_members
		WHERE tenant_id=$1 AND user_id=$2 FOR UPDATE`, s.tenantID, userID).
		Scan(&member.Level, &member.TurnoverMinor, &member.Currency); err != nil {
		return Member{}, fmt.Errorf("vip: lock member: %w", err)
	}
	if member.Currency != currency {
		return Member{}, errors.New("vip: member currency does not match")
	}
	if turnoverMinor > member.TurnoverMinor {
		member.TurnoverMinor = turnoverMinor
	}
	var target int16
	if err := tx.QueryRow(ctx, `
		SELECT level FROM vip_tiers
		WHERE tenant_id=$1 AND min_turnover_minor<=$2
		ORDER BY min_turnover_minor DESC, level DESC LIMIT 1`, s.tenantID, member.TurnoverMinor).Scan(&target); err != nil {
		return Member{}, fmt.Errorf("vip: select tier: %w", err)
	}
	if member.Level < target {
		member.Level = target
	}
	if _, err := tx.Exec(ctx, `
		UPDATE vip_members SET level=$3, turnover_minor=$4, updated_at=now()
		WHERE tenant_id=$1 AND user_id=$2`, s.tenantID, userID, member.Level, member.TurnoverMinor); err != nil {
		return Member{}, fmt.Errorf("vip: update member: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Member{}, fmt.Errorf("vip: commit tier evaluation: %w", err)
	}
	return member, nil
}

func validateVIPCurrency(currency string) error {
	if currency == "" || currency != strings.ToUpper(currency) || len(currency) < 3 || len(currency) > 8 {
		return errors.New("vip: currency must be an uppercase 3-8 character code")
	}
	return nil
}
