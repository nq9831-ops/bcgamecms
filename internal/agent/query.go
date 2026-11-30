package agent

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrNotAgent indicates that the requested user has no agent record in this tenant.
var ErrNotAgent = errors.New("agent: not an agent")

// Downline is one directly or indirectly bound user.
type Downline struct {
	UserID, ParentUserID string
	Depth                int
	BoundAt              time.Time
	MonthBetMinor        int64
	MonthCommissionMinor int64
}

// AgentSummary combines hierarchy metadata with lifetime commission snapshots.
type AgentSummary struct {
	AgentCode                           string
	Level                               int
	DownlineCount                       int
	TurnoverMinor, CommissionMinor      int64
	MonthBetMinor, MonthCommissionMinor int64
	Currency                            string
}

// ListDownlines returns up to five levels of the agent's bound users.
func (s *Store) ListDownlines(ctx context.Context, agentUserID string) ([]Downline, error) {
	return s.listDownlines(ctx, s.tenantID, agentUserID)
}

func (s *Store) ListDownlinesForTenant(ctx context.Context, tenantID, agentUserID string) ([]Downline, error) {
	return s.listDownlines(ctx, tenantID, agentUserID)
}

func (s *Store) listDownlines(ctx context.Context, tenantID, agentUserID string) ([]Downline, error) {
	if agentUserID == "" {
		return nil, errors.New("agent: agent user id is required")
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM agents WHERE tenant_id=$1 AND user_id=$2)`,
		tenantID, agentUserID).Scan(&exists); err != nil {
		return nil, fmt.Errorf("agent: check downline root: %w", err)
	}
	if !exists {
		return nil, fmt.Errorf("%w: %s", ErrNotAgent, agentUserID)
	}
	rows, err := s.pool.Query(ctx, `
		WITH RECURSIVE downline(user_id,parent_id,depth,path,bound_at) AS (
			SELECT user_id,parent_id,1,ARRAY[user_id],created_at
			FROM agents WHERE tenant_id=$1 AND parent_id=$2
			UNION ALL
			SELECT a.user_id,a.parent_id,d.depth+1,d.path||a.user_id,a.created_at
			FROM agents a JOIN downline d ON a.tenant_id=$1 AND a.parent_id=d.user_id
			WHERE d.depth<$3 AND NOT a.user_id=ANY(d.path)
		)
		SELECT user_id,parent_id,depth,bound_at FROM downline ORDER BY depth,user_id`, tenantID, agentUserID, MaxDepth)
	if err != nil {
		return nil, fmt.Errorf("agent: list downlines: %w", err)
	}
	defer rows.Close()
	downlines := make([]Downline, 0)
	for rows.Next() {
		var downline Downline
		if err := rows.Scan(&downline.UserID, &downline.ParentUserID, &downline.Depth, &downline.BoundAt); err != nil {
			return nil, fmt.Errorf("agent: scan downline: %w", err)
		}
		downline.BoundAt = downline.BoundAt.UTC()
		downlines = append(downlines, downline)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("agent: iterate downlines: %w", err)
	}
	return downlines, nil
}

// AgentSummary returns hierarchy metadata and commission totals in currency.
func (s *Store) AgentSummary(ctx context.Context, agentUserID, currency string) (AgentSummary, error) {
	return s.agentSummary(ctx, s.tenantID, agentUserID, currency)
}

func (s *Store) AgentSummaryForTenant(ctx context.Context, tenantID, agentUserID, currency string) (AgentSummary, error) {
	return s.agentSummary(ctx, tenantID, agentUserID, currency)
}

func (s *Store) agentSummary(ctx context.Context, tenantID, agentUserID, currency string) (AgentSummary, error) {
	if err := validateCommissionCurrency(currency); err != nil {
		return AgentSummary{}, err
	}
	var summary AgentSummary
	err := s.pool.QueryRow(ctx, `
		SELECT code FROM agents WHERE tenant_id=$1 AND user_id=$2`, tenantID, agentUserID).
		Scan(&summary.AgentCode)
	if errors.Is(err, pgx.ErrNoRows) {
		return AgentSummary{}, fmt.Errorf("%w: %s", ErrNotAgent, agentUserID)
	}
	if err != nil {
		return AgentSummary{}, fmt.Errorf("agent: load summary: %w", err)
	}
	level, err := hierarchyDepth(ctx, s.pool, tenantID, agentUserID)
	if err != nil {
		return AgentSummary{}, err
	}
	downlines, err := s.listDownlines(ctx, tenantID, agentUserID)
	if err != nil {
		return AgentSummary{}, err
	}
	summary.Level = level
	summary.DownlineCount = len(downlines)
	summary.Currency = currency
	if err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(base_minor),0),COALESCE(SUM(amount_minor),0)
		FROM commission_records WHERE tenant_id=$1 AND agent_id=$2 AND currency=$3`,
		tenantID, agentUserID, currency).Scan(&summary.TurnoverMinor, &summary.CommissionMinor); err != nil {
		return AgentSummary{}, fmt.Errorf("agent: sum commission summary: %w", err)
	}
	return summary, nil
}

// ListCommissionRecords returns snapshots created in [from, to).
func (s *Store) ListCommissionRecords(ctx context.Context, agentUserID string, from, to time.Time) ([]CommissionRecord, error) {
	return s.listCommissionRecords(ctx, s.tenantID, agentUserID, from, to)
}

func (s *Store) ListCommissionRecordsForTenant(ctx context.Context, tenantID, agentUserID string, from, to time.Time) ([]CommissionRecord, error) {
	return s.listCommissionRecords(ctx, tenantID, agentUserID, from, to)
}

func (s *Store) listCommissionRecords(ctx context.Context, tenantID, agentUserID string, from, to time.Time) ([]CommissionRecord, error) {
	if from.After(to) {
		return nil, errors.New("agent: commission range start must not follow end")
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
		WHERE tenant_id=$1 AND agent_id=$2 AND created_at>=$3 AND created_at<$4
		ORDER BY created_at DESC,id DESC`, tenantID, agentUserID, from, to)
	if err != nil {
		return nil, fmt.Errorf("agent: list commission records: %w", err)
	}
	defer rows.Close()
	records := make([]CommissionRecord, 0)
	for rows.Next() {
		record, err := scanCommissionRecord(rows)
		if err != nil {
			return nil, fmt.Errorf("agent: scan commission record: %w", err)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("agent: iterate commission records: %w", err)
	}
	return records, nil
}
