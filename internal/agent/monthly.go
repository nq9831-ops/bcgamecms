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
	if _, _, err := parseMonthPeriod(period); err != nil {
		return AgentSummary{}, err
	}
	summary, err := s.AgentSummary(ctx, agentUserID, currency)
	if err != nil {
		return AgentSummary{}, err
	}
	downlines, err := s.ListDownlinesForMonth(ctx, agentUserID, currency, period)
	if err != nil {
		return summary, err
	}
	for _, downline := range downlines {
		summary.MonthBetMinor += downline.MonthBetMinor
	}
	if err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(amount_minor),0)::bigint FROM commission_records
		WHERE tenant_id=$1 AND agent_id=$2 AND currency=$3 AND period=$4`,
		s.tenantID, agentUserID, currency, period).Scan(&summary.MonthCommissionMinor); err != nil {
		return summary, fmt.Errorf("agent: aggregate monthly commission: %w", err)
	}
	return summary, nil
}

// ListDownlinesForMonth returns bound users with their UTC-month bets and commissions.
func (s *Store) ListDownlinesForMonth(ctx context.Context, agentUserID, currency, period string) ([]Downline, error) {
	start, end, err := parseMonthPeriod(period)
	if err != nil {
		return nil, err
	}
	if err := validateCommissionCurrency(currency); err != nil {
		return nil, err
	}
	downlines, err := s.ListDownlines(ctx, agentUserID)
	if err != nil {
		return nil, err
	}
	if s.betsPool == nil {
		return nil, ErrBetsPoolRequired
	}
	bets, err := s.monthlyDownlineBets(ctx, downlines, currency, start, end)
	if err != nil {
		return nil, err
	}
	commissions, err := s.monthlyDownlineCommissions(ctx, downlines, currency, period)
	if err != nil {
		return nil, err
	}
	for i := range downlines {
		downlines[i].MonthBetMinor = bets[downlines[i].UserID]
		downlines[i].MonthCommissionMinor = commissions[downlines[i].UserID]
	}
	return downlines, nil
}

func (s *Store) monthlyDownlineBets(ctx context.Context, downlines []Downline, currency string, start, end time.Time) (map[string]int64, error) {
	amounts := make(map[string]int64, len(downlines))
	if len(downlines) == 0 {
		return amounts, nil
	}
	userIDs := make([]string, 0, len(downlines))
	for _, downline := range downlines {
		userIDs = append(userIDs, downline.UserID)
	}
	rows, err := s.betsPool.Query(ctx, `
		SELECT user_id,SUM(total_stake_minor)::bigint FROM bets
		WHERE tenant_id=$1 AND user_id=ANY($2) AND currency=$3 AND status=4
			AND settled_at>=$4 AND settled_at<$5
		GROUP BY user_id`, s.tenantID, userIDs, currency, start, end)
	if err != nil {
		return nil, fmt.Errorf("agent: aggregate monthly downline bets: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var userID string
		var amount int64
		if err := rows.Scan(&userID, &amount); err != nil {
			return nil, fmt.Errorf("agent: scan monthly downline bet: %w", err)
		}
		amounts[userID] = amount
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("agent: iterate monthly downline bets: %w", err)
	}
	return amounts, nil
}

func (s *Store) monthlyDownlineCommissions(ctx context.Context, downlines []Downline, currency, period string) (map[string]int64, error) {
	amounts := make(map[string]int64, len(downlines))
	if len(downlines) == 0 {
		return amounts, nil
	}
	userIDs := make([]string, 0, len(downlines))
	for _, downline := range downlines {
		userIDs = append(userIDs, downline.UserID)
	}
	rows, err := s.pool.Query(ctx, `
		SELECT agent_id,SUM(amount_minor)::bigint FROM commission_records
		WHERE tenant_id=$1 AND agent_id=ANY($2) AND currency=$3 AND period=$4
		GROUP BY agent_id`, s.tenantID, userIDs, currency, period)
	if err != nil {
		return nil, fmt.Errorf("agent: aggregate monthly downline commissions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var userID string
		var amount int64
		if err := rows.Scan(&userID, &amount); err != nil {
			return nil, fmt.Errorf("agent: scan monthly downline commission: %w", err)
		}
		amounts[userID] = amount
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("agent: iterate monthly downline commissions: %w", err)
	}
	return amounts, nil
}

// ListCommissionRecordsForMonth returns snapshots whose commission period is period.
func (s *Store) ListCommissionRecordsForMonth(ctx context.Context, agentUserID, period string) ([]CommissionRecord, error) {
	if _, _, err := parseMonthPeriod(period); err != nil {
		return nil, err
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM agents WHERE tenant_id=$1 AND user_id=$2)`,
		s.tenantID, agentUserID).Scan(&exists); err != nil {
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
		ORDER BY currency DESC,id DESC`, s.tenantID, agentUserID, period)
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
	if err != nil || len(period) != 7 || start.Year() < 1 || start.Format("2006-01") != period {
		return time.Time{}, time.Time{}, errors.New("agent: period must be a month in YYYY-MM format")
	}
	return start, start.AddDate(0, 1, 0), nil
}
