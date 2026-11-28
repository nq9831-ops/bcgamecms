// Package report provides read-only operational reports and metric definitions.
package report

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var errMultipleCurrencies = errors.New("report: currency is required when the period contains multiple currencies")

var identifierPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Config identifies the read-only domain and metric schemas.
type Config struct {
	DepositSchema  string
	WithdrawSchema string
	GameSchema     string
	MetricSchema   string
}

// Store serves reports from domain tables without modifying them.
type Store struct {
	pool          *pgxpool.Pool
	depositTable  string
	withdrawTable string
	betTable      string
	metricTable   string
}

// DailySummary contains the UTC daily totals for one tenant.
type DailySummary struct {
	TenantID                string    `json:"tenant_id"`
	Date                    string    `json:"date"`
	Currency                string    `json:"currency"`
	DepositAmountMinor      int64     `json:"deposit_amount_minor"`
	DepositCount            int64     `json:"deposit_count"`
	WithdrawalAmountMinor   int64     `json:"withdrawal_amount_minor"`
	WithdrawalCount         int64     `json:"withdrawal_count"`
	StakeAmountMinor        int64     `json:"stake_amount_minor"`
	SettledStakeAmountMinor int64     `json:"settled_stake_amount_minor"`
	PayoutAmountMinor       int64     `json:"payout_amount_minor"`
	BetCount                int64     `json:"bet_count"`
	SettledBetCount         int64     `json:"settled_bet_count"`
	GGRMinor                int64     `json:"ggr_minor"`
	NetDepositMinor         int64     `json:"net_deposit_minor"`
	GeneratedAt             time.Time `json:"generated_at"`
}

// MetricDefinition describes a governed report metric.
type MetricDefinition struct {
	Code         string   `json:"code"`
	Name         string   `json:"name"`
	Category     string   `json:"category"`
	Definition   string   `json:"definition"`
	Formula      string   `json:"formula"`
	SourceTables []string `json:"source_tables"`
	Owner        string   `json:"owner"`
	Version      int      `json:"version"`
	Status       int16    `json:"status"`
}

// NewStore validates schema identifiers and prepares qualified table names.
func NewStore(pool *pgxpool.Pool, cfg Config) (*Store, error) {
	if pool == nil {
		return nil, fmt.Errorf("report: nil database pool")
	}
	for name, value := range map[string]string{
		"deposit schema": cfg.DepositSchema, "withdraw schema": cfg.WithdrawSchema,
		"game schema": cfg.GameSchema, "metric schema": cfg.MetricSchema,
	} {
		if !identifierPattern.MatchString(value) || len(value) > 63 {
			return nil, fmt.Errorf("report: invalid %s identifier %q", name, value)
		}
	}
	return &Store{
		pool:          pool,
		depositTable:  pgx.Identifier{cfg.DepositSchema, "deposit_orders"}.Sanitize(),
		withdrawTable: pgx.Identifier{cfg.WithdrawSchema, "withdrawal_orders"}.Sanitize(),
		betTable:      pgx.Identifier{cfg.GameSchema, "bets"}.Sanitize(),
		metricTable:   pgx.Identifier{cfg.MetricSchema, "metric_definitions"}.Sanitize(),
	}, nil
}

// DailySummary returns UTC daily totals and rejects periods mixing currencies.
func (s *Store) DailySummary(ctx context.Context, tenantID string, date time.Time) (DailySummary, error) {
	return s.DailySummaryByCurrency(ctx, tenantID, date, "")
}

// DailySummaryByCurrency returns UTC daily totals, optionally restricted to one currency.
func (s *Store) DailySummaryByCurrency(ctx context.Context, tenantID string, date time.Time, currency string) (DailySummary, error) {
	if strings.TrimSpace(tenantID) == "" {
		return DailySummary{}, fmt.Errorf("report: tenant_id is required")
	}
	day := date.UTC()
	start := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
	currency = strings.TrimSpace(currency)
	args := []any{tenantID, start, start.AddDate(0, 0, 1)}
	filters := make([]string, 4)
	for i, timestamp := range []string{"credited_at", "paid_at", "settled_at", "placed_at"} {
		filters[i] = "tenant_id = $1 AND " + timestamp + " >= $2 AND " + timestamp + " < $3"
	}
	if currency != "" {
		args = append(args, currency)
		for i := range filters {
			filters[i] += " AND currency = $4"
		}
	}
	currencyQuery := fmt.Sprintf(`
		SELECT COALESCE(array_agg(currency), ARRAY[]::text[]) FROM (
			SELECT currency FROM %[1]s WHERE %[4]s AND status = 4
			UNION
			SELECT currency FROM %[2]s WHERE %[5]s AND status = 5
			UNION
			SELECT currency FROM %[3]s WHERE %[7]s AND status IN (2, 4)
		) AS report_currencies
	`, s.depositTable, s.withdrawTable, s.betTable, filters[0], filters[1], filters[2], filters[3])
	query := fmt.Sprintf(`
		SELECT
			(SELECT COALESCE(SUM(credited_minor), 0)::bigint FROM %[1]s WHERE %[4]s AND status = 4),
			(SELECT COUNT(*) FROM %[1]s WHERE %[4]s AND status = 4),
			(SELECT COALESCE(SUM(amount_minor), 0)::bigint FROM %[2]s WHERE %[5]s AND status = 5),
			(SELECT COUNT(*) FROM %[2]s WHERE %[5]s AND status = 5),
			(SELECT COALESCE(SUM(total_stake_minor), 0)::bigint FROM %[3]s WHERE %[7]s AND status IN (2, 4)),
			(SELECT COUNT(*) FROM %[3]s WHERE %[7]s AND status IN (2, 4)),
			(SELECT COALESCE(SUM(total_stake_minor), 0)::bigint FROM %[3]s WHERE %[6]s AND status = 4),
			(SELECT COALESCE(SUM(COALESCE(total_payout_minor, 0)), 0)::bigint FROM %[3]s WHERE %[6]s AND status = 4),
			(SELECT COUNT(*) FROM %[3]s WHERE %[6]s AND status = 4),
			(%[8]s)
	`, s.depositTable, s.withdrawTable, s.betTable, filters[0], filters[1], filters[2], filters[3], currencyQuery)
	got := DailySummary{TenantID: tenantID, Date: start.Format(time.DateOnly), Currency: currency, GeneratedAt: time.Now().UTC()}
	var currencies []string
	if err := s.pool.QueryRow(ctx, query, args...).Scan(
		&got.DepositAmountMinor, &got.DepositCount,
		&got.WithdrawalAmountMinor, &got.WithdrawalCount,
		&got.StakeAmountMinor, &got.BetCount,
		&got.SettledStakeAmountMinor, &got.PayoutAmountMinor, &got.SettledBetCount, &currencies,
	); err != nil {
		return DailySummary{}, fmt.Errorf("report: query daily summary: %w", err)
	}
	if currency == "" && len(currencies) > 1 {
		return DailySummary{}, errMultipleCurrencies
	}
	if currency == "" && len(currencies) == 1 {
		got.Currency = currencies[0]
	}
	got.GGRMinor = got.SettledStakeAmountMinor - got.PayoutAmountMinor
	got.NetDepositMinor = got.DepositAmountMinor - got.WithdrawalAmountMinor
	return got, nil
}

// Metrics returns the enabled metric dictionary in stable code order.
func (s *Store) Metrics(ctx context.Context) ([]MetricDefinition, error) {
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT code, name, category, definition, formula, source_tables, owner, version, status
		FROM %s ORDER BY code
	`, s.metricTable))
	if err != nil {
		return nil, fmt.Errorf("report: query metrics: %w", err)
	}
	defer rows.Close()
	metrics := make([]MetricDefinition, 0)
	for rows.Next() {
		var metric MetricDefinition
		if err := rows.Scan(&metric.Code, &metric.Name, &metric.Category, &metric.Definition,
			&metric.Formula, &metric.SourceTables, &metric.Owner, &metric.Version, &metric.Status); err != nil {
			return nil, fmt.Errorf("report: scan metric: %w", err)
		}
		metrics = append(metrics, metric)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("report: iterate metrics: %w", err)
	}
	return metrics, nil
}

// RegisterRoutes registers the admin report and metric endpoints.
func (s *Store) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/admin/reports/daily", s.handleDailySummary)
	mux.HandleFunc("GET /v1/admin/metrics", s.handleMetrics)
}

func (s *Store) handleDailySummary(w http.ResponseWriter, r *http.Request) {
	params := r.URL.Query()
	tenantID := strings.TrimSpace(params.Get("tenant_id"))
	if tenantID == "" {
		writeReportError(w, http.StatusBadRequest, "tenant_id is required")
		return
	}
	rawDate := params.Get("date")
	date, err := time.Parse(time.DateOnly, rawDate)
	if err != nil {
		writeReportError(w, http.StatusBadRequest, "date must be a valid YYYY-MM-DD date")
		return
	}
	summary, err := s.DailySummaryByCurrency(r.Context(), tenantID, date, params.Get("currency"))
	if errors.Is(err, errMultipleCurrencies) {
		writeReportError(w, http.StatusBadRequest, "currency is required when the period contains multiple currencies")
		return
	}
	if err != nil {
		writeReportError(w, http.StatusInternalServerError, "failed to generate daily summary")
		return
	}
	writeReportJSON(w, http.StatusOK, summary)
}

func (s *Store) handleMetrics(w http.ResponseWriter, r *http.Request) {
	metrics, err := s.Metrics(r.Context())
	if err != nil {
		writeReportError(w, http.StatusInternalServerError, "failed to load metrics")
		return
	}
	writeReportJSON(w, http.StatusOK, metrics)
}

func writeReportError(w http.ResponseWriter, status int, message string) {
	writeReportJSON(w, status, map[string]string{"error": message})
}

func writeReportJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		return
	}
}
