package report

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// W63 指标、ETL 与质量类型。只追加，不改动 W64/W65 独占类型与既有 DailySummary/Metrics。
const (
	W63AmountScale int64 = 1
	W63RatioScale  int64 = 1000000

	W63LayerODS = "ods"
	W63LayerDWD = "dwd"
	W63LayerDWS = "dws"
	W63LayerADS = "ads"

	W63JobRunning int16 = 0
	W63JobSuccess int16 = 1
	W63JobFailed  int16 = 2

	W63MetricStatusActive     int16 = 1
	W63MetricStatusDeprecated int16 = 2

	W63ReviewPending        = "pending"
	W63ReviewApproved       = "approved"
	W63ReviewFixturePending = "fixture_pending"
	W63ReviewDeprecated     = "deprecated"

	W63CheckCompleteness = "completeness"
	W63CheckTimeliness   = "timeliness"
	W63CheckConsistency  = "consistency"
	W63CheckAccuracy     = "accuracy"
	W63CheckValidity     = "validity"
	W63CheckUniqueness   = "uniqueness"
)

// W63RequiredMetrics 是 23 号文档补齐的 15 个指标。
var W63RequiredMetrics = []string{
	"valid_turnover", "ggr_mkt", "ngr", "bonus_cost", "commission_cost",
	"arpu", "arppu", "ftd_rate", "redeposit_rate", "retention_d7",
	"turnover_completion", "channel_success_rate", "promo_roi", "risk_hit_rate",
	"risk_false_positive",
}

// W63CSFixtureMetrics 依赖 W0 冻结 CS 契约，合流后需对真表复算。
var W63CSFixtureMetrics = []string{
	"cs_dispute_rate", "cs_win_rate", "cs_handle_hours", "cs_sla_rate",
}

// W63Config 指向报告分层与各业务域 schema；全部经 pgx.Identifier.Sanitize 后使用。
type W63Config struct {
	ReportSchema   string
	DepositSchema  string
	WithdrawSchema string
	GameSchema     string
	LedgerSchema   string
	SupportSchema  string
}

// W63Store 提供指标字典、ETL 与质量检查的可调用接口。
type W63Store struct {
	pool   *pgxpool.Pool
	cfg    W63Config
	tables w63TableNames
}

// W63Metric 是带治理字段的指标字典行。
type W63Metric struct {
	TenantID       string
	Code           string
	Name           string
	Category       string
	Definition     string
	Formula        string
	SourceTables   []string
	Owner          string
	Version        int
	Status         int16
	LineageTables  []string
	LineageTasks   []string
	ReviewStatus   string
	ReviewedBy     string
	DeprecatedAt   *time.Time
	RetentionUntil *time.Time
	UpdatedAt      time.Time
}

// W63MetricValue 是 DWS 中的可复算指标值。比率/人均类以 W63RatioScale 放大，
// 金额与笔数以 W63AmountScale 存放；始终为原币种 minor，不折算。
type W63MetricValue struct {
	TenantID    string
	Day         string
	Currency    string
	Dimension   string
	DimensionID string
	MetricCode  string
	Value       int64
	Scale       int64
	Estimated   bool
	ComputedAt  time.Time
}

// W63MetricFact 是 DWD 层来自其他业务域的原子事实，event_key 保证幂等。
type W63MetricFact struct {
	TenantID    string
	Day         time.Time
	Currency    string
	FactCode    string
	Dimension   string
	DimensionID string
	EventKey    string
	AmountMinor int64
	Count       int64
	SourceTable string
}

// W63ETLRequest 指定租户、UTC 日、币种与要重跑的层；Layers 为空时跑 ODS→DWD→DWS→ADS。
type W63ETLRequest struct {
	TenantID string
	Day      time.Time
	Currency string
	Layers   []string
}

// W63JobRun 是 etl_jobs 的一次落库快照。
type W63JobRun struct {
	JobID      string
	Name       string
	Layer      string
	Schedule   string
	LastRunAt  time.Time
	LastStatus int16
	SLAMinutes int
	Owner      string
}

// W63ETLResult 记录各层重跑行数与任务状态。
type W63ETLResult struct {
	TenantID   string
	Day        string
	Layers     []string
	RowsIn     map[string]int64
	RowsOut    map[string]int64
	Jobs       []W63JobRun
	FinishedAt time.Time
}

// W63QualityRequest 指定检查范围；CheckTypes 为空时跑六维全检。
type W63QualityRequest struct {
	TenantID   string
	Day        time.Time
	Currency   string
	JobID      string
	CheckTypes []string
}

// W63QualityResult 对应 data_quality_checks 一行并带告警/阻断语义。
type W63QualityResult struct {
	TenantID  string
	JobID     string
	CheckType string
	Metric    string
	Expected  string
	Actual    string
	Passed    bool
	Blocking  bool
	Alert     bool
	CheckedAt time.Time
}

// W63QualityReport 汇总一次六维检查。
type W63QualityReport struct {
	TenantID string
	Day      string
	Currency string
	Results  []W63QualityResult
	Blocked  bool
	Alerts   int
}

// W63DisplayAmount 只由展示层使用，estimated=true 且不进入对账路径。
type W63DisplayAmount struct {
	ValueMinor   int64
	FromCurrency string
	ToCurrency   string
	Rate         string
	Estimated    bool
	Note         string
	ConvertedAt  time.Time
}
