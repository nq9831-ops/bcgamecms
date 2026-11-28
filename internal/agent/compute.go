package agent

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"
)

const (
	// StatusPending marks a commission that has not been settled.
	StatusPending int16 = 1
	// StatusSettled marks a commission whose ledger journal committed.
	StatusSettled int16 = 2
	// StatusReversed marks a commission that must not be paid.
	StatusReversed int16 = 3
)

type commissionQueryer interface {
	QueryRow(ctx context.Context, query string, args ...any) pgx.Row
	Query(ctx context.Context, query string, args ...any) (pgx.Rows, error)
}

// ComputeCommission snapshots the effective plan and period aggregate into an idempotent record.
// An optional currency selects a specific snapshot; omitting it replays a single existing currency.
func (s *Store) ComputeCommission(ctx context.Context, agentID, period string, currencies ...string) (CommissionRecord, error) {
	if agentID == "" {
		return CommissionRecord{}, errors.New("agent: agent id is required")
	}
	if len(currencies) > 1 {
		return CommissionRecord{}, errors.New("agent: at most one commission currency is allowed")
	}
	currency := ""
	if len(currencies) == 1 {
		currency = currencies[0]
		if err := validateCommissionCurrency(currency); err != nil {
			return CommissionRecord{}, err
		}
		existing, err := findCommissionRecord(ctx, s.pool, s.tenantID, agentID, period, currency)
		if err == nil {
			return existing, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return CommissionRecord{}, fmt.Errorf("agent: find commission record: %w", err)
		}
	} else {
		existingCurrencies, err := commissionRecordCurrencies(ctx, s.pool, s.tenantID, agentID, period)
		if err != nil {
			return CommissionRecord{}, fmt.Errorf("agent: find commission currencies: %w", err)
		}
		if len(existingCurrencies) == 1 {
			return findCommissionRecord(ctx, s.pool, s.tenantID, agentID, period, existingCurrencies[0])
		}
		if len(existingCurrencies) > 1 {
			return CommissionRecord{}, errors.New("agent: commission currency is required for multi-currency periods")
		}
	}
	start, err := commissionPeriodStart(period)
	if err != nil {
		return CommissionRecord{}, err
	}
	if s.source == nil {
		return CommissionRecord{}, errors.New("agent: commission source is not configured")
	}
	totals, err := s.source.Aggregate(ctx, s.tenantID, agentID, period)
	if err != nil {
		return CommissionRecord{}, fmt.Errorf("agent: aggregate commission period: %w", err)
	}
	if err := validateCommissionCurrency(totals.Currency); err != nil {
		return CommissionRecord{}, err
	}
	if currency != "" && totals.Currency != currency {
		return CommissionRecord{}, errors.New("agent: aggregate currency does not match requested currency")
	}
	currency = totals.Currency
	existing, err := findCommissionRecord(ctx, s.pool, s.tenantID, agentID, period, currency)
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return CommissionRecord{}, fmt.Errorf("agent: find commission record: %w", err)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CommissionRecord{}, fmt.Errorf("agent: begin commission: %w", err)
	}
	defer tx.Rollback(ctx)

	var status, basis int16
	if err := tx.QueryRow(ctx, `
		SELECT status, commission_basis FROM agents
		WHERE tenant_id=$1 AND user_id=$2 FOR UPDATE`,
		s.tenantID, agentID).Scan(&status, &basis); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return CommissionRecord{}, errors.New("agent: agent not found")
		}
		return CommissionRecord{}, fmt.Errorf("agent: lock agent: %w", err)
	}
	if status != 1 {
		return CommissionRecord{}, errors.New("agent: agent is not active")
	}
	existing, err = findCommissionRecord(ctx, tx, s.tenantID, agentID, period, totals.Currency)
	if err == nil {
		if err := tx.Commit(ctx); err != nil {
			return CommissionRecord{}, fmt.Errorf("agent: commit existing commission: %w", err)
		}
		return existing, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return CommissionRecord{}, fmt.Errorf("agent: recheck commission record: %w", err)
	}

	depth, err := hierarchyDepth(ctx, tx, s.tenantID, agentID)
	if err != nil {
		return CommissionRecord{}, err
	}
	plan, err := loadCommissionPlan(ctx, tx, s.tenantID, int16(depth), basis, start)
	if err != nil {
		return CommissionRecord{}, err
	}
	var carryIn int64
	if basis == BasisNGR {
		previousPeriod := previousCommissionPeriod(period)
		err = tx.QueryRow(ctx, `
			SELECT carry_out_minor FROM commission_records
			WHERE tenant_id=$1 AND agent_id=$2 AND period=$3 AND currency=$4 AND basis=$5`,
			s.tenantID, agentID, previousPeriod, totals.Currency, basis).Scan(&carryIn)
		if errors.Is(err, pgx.ErrNoRows) {
			var hasEarlier bool
			if err := tx.QueryRow(ctx, `
				SELECT EXISTS (
					SELECT 1 FROM commission_records
					WHERE tenant_id=$1 AND agent_id=$2 AND period<$3 AND currency=$4 AND basis=$5)`,
				s.tenantID, agentID, period, totals.Currency, basis).Scan(&hasEarlier); err != nil {
				return CommissionRecord{}, fmt.Errorf("agent: check commission history: %w", err)
			}
			if hasEarlier {
				return CommissionRecord{}, errors.New("agent: previous NGR period must be computed first")
			}
		} else if err != nil {
			return CommissionRecord{}, fmt.Errorf("agent: load commission carry: %w", err)
		}
	}
	calculation, err := CalculateCommission(totals, plan, carryIn)
	if err != nil {
		return CommissionRecord{}, err
	}

	record := CommissionRecord{
		ID:            ulid.Make().String(),
		AgentID:       agentID,
		Period:        period,
		Currency:      totals.Currency,
		Basis:         basis,
		RateBP:        calculation.RateBP,
		Status:        StatusPending,
		BaseMinor:     calculation.BaseMinor,
		CarryInMinor:  calculation.CarryInMinor,
		CarryOutMinor: calculation.CarryOutMinor,
		AmountMinor:   calculation.AmountMinor,
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO commission_records
			(id, tenant_id, agent_id, period, currency, basis, base_minor, carry_in_minor,
			 carry_out_minor, rate_bp, amount_minor, status)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		record.ID, s.tenantID, record.AgentID, record.Period, record.Currency, record.Basis,
		record.BaseMinor, record.CarryInMinor, record.CarryOutMinor, record.RateBP,
		record.AmountMinor, record.Status); err != nil {
		return CommissionRecord{}, fmt.Errorf("agent: insert commission record: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return CommissionRecord{}, fmt.Errorf("agent: commit commission: %w", err)
	}
	return record, nil
}

func commissionPeriodStart(period string) (time.Time, error) {
	invalid := func() (time.Time, error) {
		return time.Time{}, errors.New("agent: period must be a month in YYYY-MM or ISO week in YYYY-Www format")
	}
	if len(period) == 7 {
		start, err := time.Parse("2006-01", period)
		if err != nil {
			return invalid()
		}
		return start, nil
	}
	if len(period) != 8 || period[4] != '-' || period[5] != 'W' {
		return invalid()
	}
	for i := range period {
		if i == 4 || i == 5 {
			continue
		}
		if period[i] < '0' || period[i] > '9' {
			return invalid()
		}
	}
	year, err := strconv.Atoi(period[:4])
	if err != nil {
		return invalid()
	}
	week, err := strconv.Atoi(period[6:])
	if err != nil || week < 1 || week > 53 {
		return invalid()
	}
	januaryFourth := time.Date(year, time.January, 4, 0, 0, 0, 0, time.UTC)
	firstMonday := januaryFourth.AddDate(0, 0, -(int(januaryFourth.Weekday())+6)%7)
	start := firstMonday.AddDate(0, 0, 7*(week-1))
	actualYear, actualWeek := start.ISOWeek()
	if actualYear != year || actualWeek != week {
		return invalid()
	}
	return start, nil
}

func validateCommissionCurrency(currency string) error {
	if currency == "" || currency != strings.ToUpper(currency) || len(currency) < 3 || len(currency) > 8 {
		return errors.New("agent: commission currency must be an uppercase 3-8 character code")
	}
	return nil
}

func commissionRecordCurrencies(ctx context.Context, q commissionQueryer, tenantID, agentID, period string) ([]string, error) {
	rows, err := q.Query(ctx, `
		SELECT currency FROM commission_records
		WHERE tenant_id=$1 AND agent_id=$2 AND period=$3 ORDER BY currency LIMIT 2`,
		tenantID, agentID, period)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var currencies []string
	for rows.Next() {
		var currency string
		if err := rows.Scan(&currency); err != nil {
			return nil, err
		}
		currencies = append(currencies, currency)
	}
	return currencies, rows.Err()
}

func previousCommissionPeriod(period string) string {
	start, _ := commissionPeriodStart(period)
	if len(period) == 7 {
		return start.AddDate(0, -1, 0).Format("2006-01")
	}
	previous := start.AddDate(0, 0, -7)
	year, week := previous.ISOWeek()
	return fmt.Sprintf("%04d-W%02d", year, week)
}

func findCommissionRecord(ctx context.Context, q commissionQueryer, tenantID, agentID, period, currency string) (CommissionRecord, error) {
	return scanCommissionRecord(q.QueryRow(ctx, `
		SELECT id, agent_id, period, currency, basis, rate_bp, status, base_minor,
		       carry_in_minor, carry_out_minor, amount_minor, COALESCE(journal_no, '')
		FROM commission_records WHERE tenant_id=$1 AND agent_id=$2 AND period=$3 AND currency=$4`,
		tenantID, agentID, period, currency))
}

func scanCommissionRecord(row pgx.Row) (CommissionRecord, error) {
	var record CommissionRecord
	err := row.Scan(&record.ID, &record.AgentID, &record.Period, &record.Currency,
		&record.Basis, &record.RateBP, &record.Status, &record.BaseMinor,
		&record.CarryInMinor, &record.CarryOutMinor, &record.AmountMinor, &record.JournalNo)
	if err != nil {
		return CommissionRecord{}, err
	}
	return record, nil
}

func hierarchyDepth(ctx context.Context, q commissionQueryer, tenantID, agentID string) (int, error) {
	rows, err := q.Query(ctx, `
		WITH RECURSIVE chain(user_id, parent_id, depth, path) AS (
		  SELECT user_id, parent_id, 1, ARRAY[user_id]
		  FROM agents WHERE tenant_id=$1 AND user_id=$2
		  UNION ALL
		  SELECT a.user_id, a.parent_id, c.depth+1, c.path || a.user_id
		  FROM agents a JOIN chain c ON a.tenant_id=$1 AND a.user_id=c.parent_id
		  WHERE NOT a.user_id=ANY(c.path)
		)
		SELECT user_id, parent_id, depth FROM chain`, tenantID, agentID)
	if err != nil {
		return 0, fmt.Errorf("agent: load hierarchy depth: %w", err)
	}
	defer rows.Close()
	seen := make(map[string]bool)
	depth := 0
	for rows.Next() {
		var userID string
		var parent sql.NullString
		var current int
		if err := rows.Scan(&userID, &parent, &current); err != nil {
			return 0, fmt.Errorf("agent: scan hierarchy depth: %w", err)
		}
		if seen[userID] || (parent.Valid && seen[parent.String]) {
			return 0, errors.New("agent: hierarchy cycle is not allowed")
		}
		seen[userID] = true
		if current > MaxDepth {
			return 0, fmt.Errorf("agent: hierarchy depth exceeds %d", MaxDepth)
		}
		depth = current
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("agent: iterate hierarchy depth: %w", err)
	}
	if depth == 0 {
		return 0, errors.New("agent: agent not found")
	}
	return depth, nil
}

func loadCommissionPlan(ctx context.Context, tx pgx.Tx, tenantID string, level, basis int16, start time.Time) (Plan, error) {
	var plan Plan
	var effectiveTo sql.NullTime
	err := tx.QueryRow(ctx, `
		SELECT level, basis, rate_bp, effective_from, effective_to
		FROM commission_plans
		WHERE tenant_id=$1 AND level=$2 AND basis=$3 AND effective_from<=$4
		  AND (effective_to IS NULL OR effective_to>$4)
		ORDER BY effective_from DESC LIMIT 1`,
		tenantID, level, basis, start).Scan(&plan.Level, &plan.Basis, &plan.RateBP, &plan.EffectiveFrom, &effectiveTo)
	if errors.Is(err, pgx.ErrNoRows) {
		return Plan{}, fmt.Errorf("agent: no effective commission plan for level %d and basis %d", level, basis)
	}
	if err != nil {
		return Plan{}, fmt.Errorf("agent: load commission plan: %w", err)
	}
	if effectiveTo.Valid {
		plan.EffectiveTo = effectiveTo.Time
	}
	return plan, nil
}
