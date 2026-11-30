package agent

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrBetsPoolRequired indicates that monthly bet aggregates need an explicit game pool.
var ErrBetsPoolRequired = errors.New("agent: bets pool is required for monthly bet aggregates")

// AgentSummaryForMonth adds UTC-month settled bets and period commissions to lifetime totals.
func (s *Store) AgentSummaryForMonth(ctx context.Context, agentUserID, currency, period string) (AgentSummary, error) {
	return s.agentSummaryForMonth(ctx, s.tenantID, agentUserID, currency, period)
}

func (s *Store) AgentSummaryForMonthForTenant(ctx context.Context, tenantID, agentUserID, currency, period string) (AgentSummary, error) {
	return s.agentSummaryForMonth(ctx, tenantID, agentUserID, currency, period)
}

func (s *Store) agentSummaryForMonth(ctx context.Context, tenantID, agentUserID, currency, period string) (AgentSummary, error) {
	start, end, err := parseMonthPeriod(period)
	if err != nil {
		return AgentSummary{}, err
	}
	summary, err := s.agentSummary(ctx, tenantID, agentUserID, currency)
	if err != nil {
		return AgentSummary{}, err
	}
	if s.betsPool == nil {
		return summary, ErrBetsPoolRequired
	}
	downlines, err := s.listDownlines(ctx, tenantID, agentUserID)
	if err != nil {
		return AgentSummary{}, err
	}
	userIDs := make([]string, 0, len(downlines))
	for _, downline := range downlines {
		userIDs = append(userIDs, downline.UserID)
	}
	if len(userIDs) > 0 {
		if err := s.betsPool.QueryRow(ctx, `
			SELECT COALESCE(SUM(total_stake_minor),0) FROM bets
			WHERE tenant_id=$1 AND user_id=ANY($2) AND currency=$3 AND status=4 AND settled_at>=$4 AND settled_at<$5`,
			tenantID, userIDs, currency, start, end).Scan(&summary.MonthBetMinor); err != nil {
			return AgentSummary{}, fmt.Errorf("agent: aggregate monthly settled bets: %w", err)
		}
	}
	if err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(amount_minor),0) FROM commission_records
		WHERE tenant_id=$1 AND agent_id=$2 AND currency=$3 AND period=$4`,
		tenantID, agentUserID, currency, period).Scan(&summary.MonthCommissionMinor); err != nil {
		return AgentSummary{}, fmt.Errorf("agent: aggregate monthly commission: %w", err)
	}
	return summary, nil
}

// ListDownlinesForMonth returns bound users with their UTC-month bets and commissions.
func (s *Store) ListDownlinesForMonth(ctx context.Context, agentUserID, currency, period string) ([]Downline, error) {
	return s.listDownlinesForMonth(ctx, s.tenantID, agentUserID, currency, period)
}

func (s *Store) ListDownlinesForMonthForTenant(ctx context.Context, tenantID, agentUserID, currency, period string) ([]Downline, error) {
	return s.listDownlinesForMonth(ctx, tenantID, agentUserID, currency, period)
}

func (s *Store) listDownlinesForMonth(ctx context.Context, tenantID, agentUserID, currency, period string) ([]Downline, error) {
	start, end, err := parseMonthPeriod(period)
	if err != nil {
		return nil, err
	}
	if err := validateCommissionCurrency(currency); err != nil {
		return nil, err
	}
	downlines, err := s.listDownlines(ctx, tenantID, agentUserID)
	if err != nil {
		return nil, err
	}
	if s.betsPool == nil {
		return nil, ErrBetsPoolRequired
	}
	if len(downlines) == 0 {
		return downlines, nil
	}
	userIDs := make([]string, 0, len(downlines))
	for _, downline := range downlines {
		userIDs = append(userIDs, downline.UserID)
	}
	rows, err := s.betsPool.Query(ctx, `
		SELECT user_id,SUM(total_stake_minor) FROM bets
		WHERE tenant_id=$1 AND user_id=ANY($2) AND currency=$3 AND status=4 AND settled_at>=$4 AND settled_at<$5
		GROUP BY user_id`, tenantID, userIDs, currency, start, end)
	if err != nil {
		return nil, fmt.Errorf("agent: aggregate monthly downline bets: %w", err)
	}
	bets := make(map[string]int64, len(downlines))
	for rows.Next() {
		var userID string
		var amount int64
		if err := rows.Scan(&userID, &amount); err != nil {
			rows.Close()
			return nil, fmt.Errorf("agent: scan monthly downline bet: %w", err)
		}
		bets[userID] = amount
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("agent: iterate monthly downline bets: %w", err)
	}
	rows.Close()
	rows, err = s.pool.Query(ctx, `
		SELECT agent_id,SUM(amount_minor) FROM commission_records
		WHERE tenant_id=$1 AND agent_id=ANY($2) AND currency=$3 AND period=$4
		GROUP BY agent_id`, tenantID, userIDs, currency, period)
	if err != nil {
		return nil, fmt.Errorf("agent: aggregate monthly downline commissions: %w", err)
	}
	defer rows.Close()
	commissions := make(map[string]int64, len(downlines))
	for rows.Next() {
		var userID string
		var amount int64
		if err := rows.Scan(&userID, &amount); err != nil {
			return nil, fmt.Errorf("agent: scan monthly downline commission: %w", err)
		}
		commissions[userID] = amount
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("agent: iterate monthly downline commissions: %w", err)
	}
	for i := range downlines {
		downlines[i].MonthBetMinor = bets[downlines[i].UserID]
		downlines[i].MonthCommissionMinor = commissions[downlines[i].UserID]
	}
	return downlines, nil
}

// ListCommissionRecordsForMonth returns snapshots whose commission period is period.
func (s *Store) ListCommissionRecordsForMonth(ctx context.Context, agentUserID, period string) ([]CommissionRecord, error) {
	return s.listCommissionRecordsForMonth(ctx, s.tenantID, agentUserID, period)
}

func (s *Store) ListCommissionRecordsForMonthForTenant(ctx context.Context, tenantID, agentUserID, period string) ([]CommissionRecord, error) {
	return s.listCommissionRecordsForMonth(ctx, tenantID, agentUserID, period)
}

func (s *Store) listCommissionRecordsForMonth(ctx context.Context, tenantID, agentUserID, period string) ([]CommissionRecord, error) {
	if _, _, err := parseMonthPeriod(period); err != nil {
		return nil, err
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM agents WHERE tenant_id=$1 AND user_id=$2)`,
		tenantID, agentUserID).Scan(&exists); err != nil {
		return nil, fmt.Errorf("agent: check commission owner: %w", err)
	}
	if !exists {
		return nil, fmt.Errorf("%w: %s", ErrNotAgent, agentUserID)
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id,agent_id,period,currency,basis,rate_bp,status,base_minor,
		       carry_in_minor,carry_out_minor,amount_minor,COALESCE(journal_no,'')
		FROM commission_records
		WHERE tenant_id=$1 AND agent_id=$2 AND period=$3
		ORDER BY period DESC,currency DESC,id DESC`, tenantID, agentUserID, period)
	if err != nil {
		return nil, fmt.Errorf("agent: list monthly commission records: %w", err)
	}
	defer rows.Close()
	records := make([]CommissionRecord, 0)
	for rows.Next() {
		record, err := scanCommissionRecord(rows)
		if err != nil {
			return nil, fmt.Errorf("agent: scan monthly commission record: %w", err)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("agent: iterate monthly commission records: %w", err)
	}
	return records, nil
}

func parseMonthPeriod(period string) (time.Time, time.Time, error) {
	start, err := time.Parse("2006-01", period)
	if err != nil || len(period) != 7 {
		return time.Time{}, time.Time{}, errors.New("agent: period must be a month in YYYY-MM format")
	}
	return start, start.AddDate(0, 1, 0), nil
}
