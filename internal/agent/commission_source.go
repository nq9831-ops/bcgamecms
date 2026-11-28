package agent

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// BetSource aggregates settled game bets for an agent's active downline.
type BetSource struct{ pool *pgxpool.Pool }

// NewBetSource creates a source whose pool can read bets and agents.
func NewBetSource(pool *pgxpool.Pool) *BetSource { return &BetSource{pool: pool} }

// Aggregate returns monthly turnover and NGR for direct and indirect downlines.
func (s *BetSource) Aggregate(ctx context.Context, tenantID, agentID, period string) (PeriodTotals, error) {
	start, err := time.Parse("2006-01", period)
	if err != nil || len(period) != 7 {
		return PeriodTotals{}, errors.New("agent: period must be a month in YYYY-MM format")
	}
	end := start.AddDate(0, 1, 0)
	rows, err := s.pool.Query(ctx, `
		WITH RECURSIVE downline(user_id,parent_id,path,depth) AS (
			SELECT user_id,parent_id,ARRAY[user_id],1 FROM agents
			WHERE tenant_id=$1 AND parent_id=$2 AND status=1
			UNION ALL
			SELECT a.user_id,a.parent_id,d.path||a.user_id,d.depth+1
			FROM agents a JOIN downline d ON a.tenant_id=$1 AND a.parent_id=d.user_id
			WHERE a.status=1 AND d.depth<$3 AND NOT a.user_id=ANY(d.path)
		)
		SELECT b.currency,SUM(b.total_stake_minor),SUM(b.total_stake_minor-COALESCE(b.total_payout_minor,0))
		FROM bets b JOIN downline d ON d.user_id=b.user_id
		WHERE b.tenant_id=$1 AND b.status=4 AND b.settled_at>=$4 AND b.settled_at<$5
		GROUP BY b.currency ORDER BY b.currency LIMIT 2`, tenantID, agentID, MaxDepth, start, end)
	if err != nil {
		return PeriodTotals{}, fmt.Errorf("agent: aggregate settled bets: %w", err)
	}
	defer rows.Close()
	var totals PeriodTotals
	count := 0
	for rows.Next() {
		var currency string
		var turnover, ngr int64
		if err := rows.Scan(&currency, &turnover, &ngr); err != nil {
			return PeriodTotals{}, fmt.Errorf("agent: scan bet aggregate: %w", err)
		}
		if count > 0 {
			return PeriodTotals{}, errors.New("agent: multiple bet currencies are not supported")
		}
		totals = PeriodTotals{TurnoverMinor: turnover, NGRMinor: ngr, Currency: currency}
		count++
	}
	if err := rows.Err(); err != nil {
		return PeriodTotals{}, fmt.Errorf("agent: iterate bet aggregates: %w", err)
	}
	return totals, nil
}
