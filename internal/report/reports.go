package report

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"bcgame/internal/export"
)

// EnsureDefinitions registers the nine governed report definitions for a tenant.
// Filters carries the definition document, delay and refresh time alongside the
// declared dimensions so report_definitions stays the single registry.
func (s *W64Store) EnsureDefinitions(ctx context.Context, tenantID string) error {
	if strings.TrimSpace(tenantID) == "" {
		return fmt.Errorf("report: w64 tenant_id is required")
	}
	for _, definition := range W64Definitions {
		filters, err := json.Marshal(map[string]any{
			"doc": definition.Doc, "data_delay": definition.Delay, "refresh_at": definition.Refresh,
			"dimensions": definition.Dimensions, "metrics": definition.Metrics,
		})
		if err != nil {
			return fmt.Errorf("report: w64 marshal definition %s: %w", definition.Code, err)
		}
		if _, err := s.pool.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %s (id,tenant_id,code,name,metrics,dimensions,filters,schedule,owner,status)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,1)
			ON CONFLICT (tenant_id,code) DO UPDATE SET
				name=EXCLUDED.name, metrics=EXCLUDED.metrics, dimensions=EXCLUDED.dimensions,
				filters=EXCLUDED.filters, schedule=EXCLUDED.schedule, owner=EXCLUDED.owner, status=1`, s.tables.definitions),
			tenantID+":"+definition.Code, tenantID, definition.Code, definition.Name,
			definition.Metrics, definition.Dimensions, string(filters), definition.Refresh, definition.Owner); err != nil {
			return fmt.Errorf("report: w64 upsert definition %s: %w", definition.Code, err)
		}
	}
	return nil
}

// Report returns one governed report with freshness metadata. The caller scope
// is authoritative: tenant comes from the context, never from query arguments.
func (s *W64Store) Report(ctx context.Context, scope W64Scope, code, day, currency, dimension, dimensionID string) (W64Report, error) {
	if scope.TenantID == "" || !scope.HasPermission("reports.view") {
		return W64Report{}, fmt.Errorf("report: w64 forbidden")
	}
	var name, doc, delay, refresh, owner string
	var declaredMetrics, declaredDimensions []string
	err := s.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT name, metrics, dimensions, filters->>'doc', filters->>'data_delay',
		       filters->>'refresh_at', owner FROM %s
		WHERE tenant_id=$1 AND code=$2 AND status=1`, s.tables.definitions), scope.TenantID, code).
		Scan(&name, &declaredMetrics, &declaredDimensions, &doc, &delay, &refresh, &owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return W64Report{}, fmt.Errorf("report: w64 unknown report %q", code)
	}
	if err != nil {
		return W64Report{}, fmt.Errorf("report: w64 query definition: %w", err)
	}
	allowed := make(map[string]bool, len(declaredMetrics))
	for _, metric := range declaredMetrics {
		allowed[metric] = true
	}
	started := time.Now().UTC()
	dayTime, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return W64Report{}, fmt.Errorf("report: w64 invalid day %q", day)
	}
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT metric_code, value, dimension, dimension_id FROM %s
		WHERE tenant_id=$1 AND day=$2 AND currency=$3`, s.tables.dws), scope.TenantID, dayTime, currency)
	if err != nil {
		return W64Report{}, fmt.Errorf("report: w64 query dws: %w", err)
	}
	defer rows.Close()
	sums := make(map[string]int64)
	averages := make(map[string][]int64)
	details := make(map[string]string)
	dimensions := make(map[string]bool)
	for _, d := range declaredDimensions {
		dimensions[d] = true
	}
	for rows.Next() {
		var metric, dim, dimID string
		var value int64
		if err := rows.Scan(&metric, &value, &dim, &dimID); err != nil {
			return W64Report{}, fmt.Errorf("report: w64 scan dws: %w", err)
		}
		if !allowed[metric] {
			continue
		}
		if dim == "agent" && !scope.MatchesAgentID(dimID) {
			continue
		}
		if dim == "region" && scope.Region != "" && dimID != "" && dimID != scope.Region {
			continue
		}
		if dimension != "" && dim == dimension && dimensionID != "" && dimID != dimensionID {
			continue
		}
		details[metric] = dimID
		if dim == ratioDimension(metric) {
			averages[metric] = append(averages[metric], value)
		} else {
			sums[metric] += value
		}
	}
	if err := rows.Err(); err != nil {
		return W64Report{}, fmt.Errorf("report: w64 iterate dws: %w", err)
	}
	metrics := make([]W64MetricValue, 0, len(declaredMetrics))
	for _, metric := range declaredMetrics {
		scale := int64(1)
		value, ok := sums[metric]
		if values := averages[metric]; len(values) > 0 {
			var total int64
			for _, v := range values {
				total += v
			}
			value, ok, scale = total/int64(len(values)), true, W64RatioScale
		}
		if !ok {
			continue
		}
		metrics = append(metrics, W64MetricValue{
			Code: metric, Value: value, Scale: scale,
			Dimension: ratioDimension(metric), DimensionID: details[metric],
			Estimated: strings.Contains(doc, "fixture"),
		})
	}
	meta := W64Meta{Doc: doc, Delay: delay, RefreshedAt: refresh, Owner: owner}
	err = s.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT data_updated_at, version FROM %s
		WHERE tenant_id=$1 AND day=$2 AND currency=$3`, s.tables.ads), scope.TenantID, dayTime, currency).
		Scan(&meta.DataUpdatedAt, &meta.Version)
	if errors.Is(err, pgx.ErrNoRows) {
		meta.DataUpdatedAt, meta.Version = started, 0
	} else if err != nil {
		return W64Report{}, fmt.Errorf("report: w64 query meta: %w", err)
	}
	return W64Report{
		TenantID: scope.TenantID, Code: code, Name: name, Day: day, Currency: currency,
		Metrics: metrics, Meta: meta,
	}, nil
}

// ratioDimension marks the ratio metrics that are averaged at scale 1e6 rather
// than summed; amounts and counts remain minor integers.
func ratioDimension(metric string) string {
	switch metric {
	case "channel_success_rate", "risk_hit_rate", "risk_false_positive", "cs_dispute_rate",
		"cs_win_rate", "cs_sla_rate", "promo_roi", "ftd_rate", "redeposit_rate", "retention_d7":
		return "tenant"
	default:
		return ""
	}
}

// RegisterReportRoutes mounts the W64 endpoints. Production callers should
// supply a registrar that authenticates and injects W64Scope first.
func (s *W64Store) RegisterReportRoutes(mux *http.ServeMux) {
	s.RegisterReportRoutesWith(func(method, pattern string, handler http.HandlerFunc) {
		mux.HandleFunc(method+" "+pattern, handler)
	})
}

// RegisterReportRoutesWith is the injectable counterpart used by admin wiring.
func (s *W64Store) RegisterReportRoutesWith(register func(method, pattern string, handler http.HandlerFunc)) {
	register(http.MethodGet, "/v1/admin/reports/{code}", s.handleReport)
	register(http.MethodGet, "/v1/admin/reports/{code}/drilldown", s.handleDrilldown)
	register(http.MethodPost, "/v1/admin/reports/{code}/export", s.handleExport)
	register(http.MethodGet, "/v1/admin/data-quality", s.handleDataQuality)
	register(http.MethodGet, "/v1/agent/reports/summary", s.handleAgentSummary)
	register(http.MethodGet, "/v1/admin/export-jobs", s.handleExportJobs)
}

func w64Authorize(w http.ResponseWriter, r *http.Request, permission string) (W64Scope, bool) {
	scope, ok := W64ScopeFromContext(r.Context())
	if !ok {
		writeReportError(w, http.StatusUnauthorized, "authenticated identity required")
		return W64Scope{}, false
	}
	if !scope.HasPermission(permission) {
		writeReportError(w, http.StatusForbidden, "permission "+permission+" required")
		return W64Scope{}, false
	}
	return scope, true
}

func w64Query(w http.ResponseWriter, r *http.Request) (day, currency, dimension, dimensionID string, ok bool) {
	day = r.URL.Query().Get("date")
	if day == "" {
		day = time.Now().UTC().Format(time.DateOnly)
	}
	if _, err := time.Parse(time.DateOnly, day); err != nil {
		writeReportError(w, http.StatusBadRequest, "date must be YYYY-MM-DD")
		return "", "", "", "", false
	}
	currency = r.URL.Query().Get("currency")
	if currency == "" {
		writeReportError(w, http.StatusBadRequest, "currency is required")
		return "", "", "", "", false
	}
	return day, currency, r.URL.Query().Get("dimension"), r.URL.Query().Get("dimension_id"), true
}

func (s *W64Store) handleReport(w http.ResponseWriter, r *http.Request) {
	scope, ok := w64Authorize(w, r, "reports.view")
	if !ok {
		return
	}
	day, currency, dimension, dimensionID, ok := w64Query(w, r)
	if !ok {
		return
	}
	got, err := s.Report(r.Context(), scope, r.PathValue("code"), day, currency, dimension, dimensionID)
	if err != nil {
		writeReportError(w, http.StatusNotFound, "report unavailable")
		return
	}
	writeReportJSON(w, http.StatusOK, got)
}

func (s *W64Store) handleDrilldown(w http.ResponseWriter, r *http.Request) {
	scope, ok := w64Authorize(w, r, "reports.view")
	if !ok {
		return
	}
	day, currency, dimension, dimensionID, ok := w64Query(w, r)
	if !ok {
		return
	}
	rows, err := s.Drilldown(r.Context(), scope, r.PathValue("code"), day, currency, dimension, dimensionID)
	if err != nil {
		writeReportError(w, http.StatusBadRequest, "drilldown failed")
		return
	}
	writeReportJSON(w, http.StatusOK, rows)
}

func (s *W64Store) handleExport(w http.ResponseWriter, r *http.Request) {
	scope, ok := w64Authorize(w, r, "reports.export")
	if !ok {
		return
	}
	day, currency, _, _, ok := w64Query(w, r)
	if !ok {
		return
	}
	purpose := strings.TrimSpace(r.URL.Query().Get("purpose"))
	if purpose == "" {
		purpose = "报表导出 " + r.PathValue("code")
	}
	estimated := 1000
	if raw := r.URL.Query().Get("estimated_rows"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			writeReportError(w, http.StatusBadRequest, "estimated_rows must be positive")
			return
		}
		estimated = parsed
	}
	job, err := s.RequestExport(r.Context(), scope, r.PathValue("code"), purpose, estimated, day, currency)
	if err != nil {
		writeReportError(w, http.StatusBadGateway, "export request rejected")
		return
	}
	writeReportJSON(w, http.StatusOK, job)
}

// RequestExport only builds the W0 request; masking, watermark, row limits,
// 24h expiry and audit stay inside the W0 export store.
func (s *W64Store) RequestExport(ctx context.Context, scope W64Scope, code, purpose string, estimatedRows int, day, currency string) (export.Job, error) {
	if s.exporter == nil {
		return export.Job{}, fmt.Errorf("report: w64 exporter not configured")
	}
	if scope.TenantID == "" || !scope.HasPermission("reports.export") {
		return export.Job{}, fmt.Errorf("report: w64 forbidden")
	}
	query := map[string]any{
		"tenant_id": scope.TenantID, "report_code": code, "day": day, "currency": currency,
		"agent_line": scope.AgentLine, "region": scope.Region,
	}
	return s.exporter.Request(ctx, scope.TenantID, scope.UserID, purpose, code, query, estimatedRows)
}

func (s *W64Store) handleDataQuality(w http.ResponseWriter, r *http.Request) {
	scope, ok := w64Authorize(w, r, "reports.view")
	if !ok {
		return
	}
	checks, err := s.DataQuality(r.Context(), scope)
	if err != nil {
		writeReportError(w, http.StatusInternalServerError, "data quality unavailable")
		return
	}
	writeReportJSON(w, http.StatusOK, checks)
}

// DataQuality returns the caller tenant's six-dimension checks only.
func (s *W64Store) DataQuality(ctx context.Context, scope W64Scope) ([]W64QualityCheck, error) {
	if scope.TenantID == "" {
		return nil, fmt.Errorf("report: w64 forbidden")
	}
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT tenant_id, job_id, check_type, COALESCE(metric,''), COALESCE(expected,''),
		       COALESCE(actual,''), passed, checked_at FROM %s
		WHERE tenant_id=$1 ORDER BY checked_at DESC, id DESC`, s.tables.quality), scope.TenantID)
	if err != nil {
		return nil, fmt.Errorf("report: w64 query quality: %w", err)
	}
	defer rows.Close()
	checks := make([]W64QualityCheck, 0)
	for rows.Next() {
		var check W64QualityCheck
		var checkedAt time.Time
		if err := rows.Scan(&check.TenantID, &check.JobID, &check.CheckType, &check.Metric,
			&check.Expected, &check.Actual, &check.Passed, &checkedAt); err != nil {
			return nil, fmt.Errorf("report: w64 scan quality: %w", err)
		}
		check.CheckedAt = checkedAt.UTC().Format(time.RFC3339)
		checks = append(checks, check)
	}
	return checks, rows.Err()
}

func (s *W64Store) handleAgentSummary(w http.ResponseWriter, r *http.Request) {
	scope, ok := w64Authorize(w, r, "reports.view")
	if !ok {
		return
	}
	day, currency, _, _, ok := w64Query(w, r)
	if !ok {
		return
	}
	summary, err := s.AgentSummary(r.Context(), scope, day, currency)
	if err != nil {
		writeReportError(w, http.StatusForbidden, "agent summary unavailable")
		return
	}
	writeReportJSON(w, http.StatusOK, summary)
}

// AgentSummary restricts the agent report to the caller's agency line and region.
func (s *W64Store) AgentSummary(ctx context.Context, scope W64Scope, day, currency string) (W64AgentSummary, error) {
	if scope.TenantID == "" || scope.AgentLine == "" || scope.Region == "" {
		return W64AgentSummary{}, fmt.Errorf("report: w64 agent scope required")
	}
	var registered int
	if err := s.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT count(*) FROM %s WHERE tenant_id=$1 AND code='agent' AND status=1`, s.tables.definitions),
		scope.TenantID).Scan(&registered); err != nil || registered == 0 {
		return W64AgentSummary{}, fmt.Errorf("report: w64 agent report not available for tenant")
	}
	summary := W64AgentSummary{
		TenantID: scope.TenantID, Line: scope.AgentLine, Region: scope.Region,
		Day: day, Currency: currency, Metrics: make([]W64MetricValue, 0),
	}
	dayTime, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return W64AgentSummary{}, fmt.Errorf("report: w64 invalid day: %w", err)
	}
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT metric_code, value, dimension, dimension_id FROM %s
		WHERE tenant_id=$1 AND day=$2 AND currency=$3 AND dimension='agent'`, s.tables.dws),
		scope.TenantID, dayTime, currency)
	if err != nil {
		return W64AgentSummary{}, fmt.Errorf("report: w64 query agent summary: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var metric, dim, dimID string
		var value int64
		if err := rows.Scan(&metric, &value, &dim, &dimID); err != nil {
			return W64AgentSummary{}, fmt.Errorf("report: w64 scan agent summary: %w", err)
		}
		if !scope.MatchesAgentID(dimID) {
			continue
		}
		summary.Metrics = append(summary.Metrics, W64MetricValue{
			Code: metric, Value: value, Scale: 1, Dimension: dim, DimensionID: dimID,
		})
	}
	return summary, rows.Err()
}

func (s *W64Store) handleExportJobs(w http.ResponseWriter, r *http.Request) {
	scope, ok := w64Authorize(w, r, "export.view")
	if !ok {
		return
	}
	jobs, err := s.ExportJobs(r.Context(), scope)
	if err != nil {
		writeReportError(w, http.StatusInternalServerError, "export jobs unavailable")
		return
	}
	writeReportJSON(w, http.StatusOK, jobs)
}

// ExportJobs reads the caller tenant's export job list; no file is produced here.
func (s *W64Store) ExportJobs(ctx context.Context, scope W64Scope) ([]W64ExportJob, error) {
	if scope.TenantID == "" || !scope.HasPermission("export.view") {
		return nil, fmt.Errorf("report: w64 forbidden")
	}
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT id, tenant_id, requested_by, purpose, object_type, status, created_at
		FROM %s WHERE tenant_id=$1 ORDER BY created_at DESC, id DESC`, s.tables.exportJobs), scope.TenantID)
	if err != nil {
		return nil, fmt.Errorf("report: w64 query export jobs: %w", err)
	}
	defer rows.Close()
	jobs := make([]W64ExportJob, 0)
	for rows.Next() {
		var job W64ExportJob
		var createdAt time.Time
		if err := rows.Scan(&job.ID, &job.TenantID, &job.RequestedBy, &job.Purpose,
			&job.ObjectType, &job.Status, &createdAt); err != nil {
			return nil, fmt.Errorf("report: w64 scan export jobs: %w", err)
		}
		job.CreatedAt = createdAt.UTC().Format(time.RFC3339)
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}
