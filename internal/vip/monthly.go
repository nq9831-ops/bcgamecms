package vip

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrBetsPoolRequired indicates that monthly growth cannot be read without a game pool.
var ErrBetsPoolRequired = errors.New("vip: bets pool is required for monthly growth")

// MonthlySummary contains read-only monthly VIP aggregates in minor currency units.
type MonthlySummary struct {
	Period      string
	GrowthMinor int64
	RebateMinor int64
	Currency    string
}

// MonthlySummary returns growth settled during period and rebates created during period.
// Period must be YYYY-MM and bounds are interpreted as UTC [month start, next month start).
// If no bets pool is configured, RebateMinor is still returned with ErrBetsPoolRequired.
func (s *Store) MonthlySummary(ctx context.Context, userID, currency, period string) (MonthlySummary, error) {
	return s.MonthlySummaryForTenant(ctx, s.tenantID, userID, currency, period)
}

func (s *Store) MonthlySummaryForTenant(ctx context.Context, tenantID, userID, currency, period string) (MonthlySummary, error) {
	if userID == "" {
		return MonthlySummary{}, fmt.Errorf("%w: user is required", ErrInvalidArgument)
	}
	if err := validateVIPCurrency(currency); err != nil {
		return MonthlySummary{}, fmt.Errorf("%w: %v", ErrInvalidArgument, err)
	}
	start, err := time.Parse("2006-01", period)
	if err != nil || start.Format("2006-01") != period {
		return MonthlySummary{}, fmt.Errorf("%w: period must be YYYY-MM", ErrInvalidArgument)
	}
	end := start.AddDate(0, 1, 0)
	summary := MonthlySummary{Period: period, Currency: currency}

	if err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(amount_minor),0)::bigint FROM rebate_records
		WHERE tenant_id=$1 AND user_id=$2 AND currency=$3 AND status=$4
			AND created_at>=$5 AND created_at<$6`,
		tenantID, userID, currency, RebateSettled, start, end).Scan(&summary.RebateMinor); err != nil {
		return summary, fmt.Errorf("vip: monthly rebate: %w", err)
	}
	if s.betsPool == nil {
		return summary, ErrBetsPoolRequired
	}
	if err := s.betsPool.QueryRow(ctx, `
		SELECT COALESCE(SUM(total_stake_minor),0)::bigint FROM bets
		WHERE tenant_id=$1 AND user_id=$2 AND currency=$3 AND status=4
			AND settled_at>=$4 AND settled_at<$5`,
		tenantID, userID, currency, start, end).Scan(&summary.GrowthMinor); err != nil {
		return summary, fmt.Errorf("vip: monthly growth: %w", err)
	}
	return summary, nil
}
