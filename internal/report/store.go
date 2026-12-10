package report

import (
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type w63TableNames struct {
	metricDefs     string
	metricVersions string
	reportDefs     string
	etlJobs        string
	qualityChecks  string
	qualityRules   string
	qualitySamples string
	quarantine     string
	dwdOrders      string
	dwdBets        string
	dwdFacts       string
	dwdCS          string
	dwsDaily       string
	adsDaily       string
	odsEvents      string
	fxRates        string
}

// NewW63Store 校验所有 schema 标识并准备引用名；不修改既有 NewStore/Store。
func NewW63Store(pool *pgxpool.Pool, cfg W63Config) (*W63Store, error) {
	if pool == nil {
		return nil, fmt.Errorf("report: nil database pool")
	}
	for name, value := range map[string]string{
		"report schema": cfg.ReportSchema, "deposit schema": cfg.DepositSchema,
		"withdraw schema": cfg.WithdrawSchema, "game schema": cfg.GameSchema,
		"ledger schema": cfg.LedgerSchema, "support schema": cfg.SupportSchema,
	} {
		if !identifierPattern.MatchString(value) || len(value) > 63 {
			return nil, fmt.Errorf("report: invalid %s identifier %q", name, value)
		}
	}
	r := cfg.ReportSchema
	return &W63Store{
		pool: pool,
		cfg:  cfg,
		tables: w63TableNames{
			metricDefs:     pgx.Identifier{r, "metric_definitions"}.Sanitize(),
			metricVersions: pgx.Identifier{r, "metric_versions"}.Sanitize(),
			reportDefs:     pgx.Identifier{r, "report_definitions"}.Sanitize(),
			etlJobs:        pgx.Identifier{r, "etl_jobs"}.Sanitize(),
			qualityChecks:  pgx.Identifier{r, "data_quality_checks"}.Sanitize(),
			qualityRules:   pgx.Identifier{r, "report_quality_rules"}.Sanitize(),
			qualitySamples: pgx.Identifier{r, "report_quality_samples"}.Sanitize(),
			quarantine:     pgx.Identifier{r, "report_dq_quarantine"}.Sanitize(),
			dwdOrders:      pgx.Identifier{r, "report_dwd_orders"}.Sanitize(),
			dwdBets:        pgx.Identifier{r, "report_dwd_bets"}.Sanitize(),
			dwdFacts:       pgx.Identifier{r, "report_dwd_metric_facts"}.Sanitize(),
			dwdCS:          pgx.Identifier{r, "report_dwd_cs_tickets"}.Sanitize(),
			dwsDaily:       pgx.Identifier{r, "report_dws_daily"}.Sanitize(),
			adsDaily:       pgx.Identifier{r, "report_ads_daily_business"}.Sanitize(),
			odsEvents:      pgx.Identifier{r, "report_ods_events"}.Sanitize(),
			fxRates:        pgx.Identifier{r, "report_fx_rates"}.Sanitize(),
		},
	}, nil
}

func (s *W63Store) table(schema, name string) string {
	return pgx.Identifier{schema, name}.Sanitize()
}

func (s *W63Store) dayBounds(day time.Time) (time.Time, time.Time) {
	utc := day.UTC()
	start := time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC)
	return start, start.AddDate(0, 0, 1)
}

// w64Qualified builds a schema-qualified relation from validated identifiers.
func w64Qualified(schema, table string) string {
	return pgx.Identifier{schema}.Sanitize() + "." + pgx.Identifier{table}.Sanitize()
}

// NewW64Store validates and prepares the report delivery store.
func NewW64Store(pool *pgxpool.Pool, cfg W64Config) (*W64Store, error) {
	if pool == nil {
		return nil, fmt.Errorf("report: w64 nil pool")
	}
	for name, value := range map[string]string{
		"report schema": cfg.ReportSchema, "admin schema": cfg.AdminSchema,
	} {
		if !identifierPattern.MatchString(value) || len(value) > 63 {
			return nil, fmt.Errorf("report: w64 invalid %s %q", name, value)
		}
	}
	if cfg.PIISchema != "" && (!identifierPattern.MatchString(cfg.PIISchema) || len(cfg.PIISchema) > 63) {
		return nil, fmt.Errorf("report: w64 invalid pii schema %q", cfg.PIISchema)
	}
	return &W64Store{
		pool: pool, cfg: cfg,
		tables: w64Tables{
			reportSchema: cfg.ReportSchema, adminSchema: cfg.AdminSchema,
			definitions: w64Qualified(cfg.ReportSchema, "report_definitions"),
			dws:         w64Qualified(cfg.ReportSchema, "report_dws_daily"),
			ads:         w64Qualified(cfg.ReportSchema, "report_ads_daily_business"),
			dwdOrders:   w64Qualified(cfg.ReportSchema, "report_dwd_orders"),
			dwdBets:     w64Qualified(cfg.ReportSchema, "report_dwd_bets"),
			quality:     w64Qualified(cfg.ReportSchema, "data_quality_checks"),
			exportJobs:  w64Qualified(cfg.AdminSchema, "export_jobs"),
			pii:         w64Qualified(cfg.PIISchema, "user_pii"),
		},
	}, nil
}

// SetExporter injects the W0 export store; without it export requests fail
// loudly instead of silently creating unmanaged jobs.
func (s *W64Store) SetExporter(exporter W64Exporter) {
	s.exporter = exporter
}
