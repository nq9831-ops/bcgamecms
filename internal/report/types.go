package report

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"bcgame/internal/export"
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

// W64 类型只追加，不改动 W63/W65 类型与既有 DailySummary/Metrics。
// 所有金额均为原币种 minor 整数，不折算；比率以 1e6 放大存放。
const W64RatioScale int64 = 1000000

// W64ReportCodes 是九张报表的固定 code 顺序；每张在 report_definitions 登记。
var W64ReportCodes = []string{
	"business_daily", "finance", "channel", "game", "user",
	"agent", "campaign", "risk", "compliance",
}

// W64Definition 是报表的治理定义，写入 report_definitions 的 filters 文档字段。
type W64Definition struct {
	Code       string   `json:"code"`
	Name       string   `json:"name"`
	Metrics    []string `json:"metrics"`
	Dimensions []string `json:"dimensions"`
	Doc        string   `json:"doc"`
	Delay      string   `json:"data_delay"`
	Refresh    string   `json:"refresh_at"`
	Owner      string   `json:"owner"`
}

// W64Definitions 是九张报表的登记清单（定义文档/刷新时间/延迟/负责人）。
var W64Definitions = []W64Definition{
	{"business_daily", "经营日报", []string{"deposit_amount", "withdrawal_amount", "net_deposit", "stake_amount", "ggr", "active_users"}, []string{"tenant", "user", "channel", "game"}, "经营日报定义：UTC 自然日充值/提现/投注/派彩/GGR 与活跃用户，扩展 DailySummary 口径", "T+1 02:00 UTC", "0 2 * * *", "w09"},
	{"finance", "财务报表", []string{"deposit_amount", "withdrawal_amount", "net_deposit"}, []string{"tenant", "currency", "channel"}, "财务报表定义：资金流入流出与净充值，按原币种 minor 计", "T+1 02:30 UTC", "30 2 * * *", "finance"},
	{"channel", "通道报表", []string{"deposit_amount", "channel_success_rate"}, []string{"tenant", "channel"}, "通道报表定义：分通道充值金额与成功率", "T+1 02:30 UTC", "30 2 * * *", "payments"},
	{"game", "游戏报表", []string{"stake_amount", "ggr", "valid_turnover"}, []string{"tenant", "game"}, "游戏报表定义：分游戏注额、GGR 与有效流水", "T+1 02:00 UTC", "0 2 * * *", "game"},
	{"user", "用户报表", []string{"active_users", "arpu", "arppu"}, []string{"tenant", "user", "region"}, "用户报表定义：活跃/付费用户与人均指标", "T+1 03:00 UTC", "0 3 * * *", "growth"},
	{"agent", "代理报表", []string{"valid_turnover", "commission_cost"}, []string{"tenant", "agent"}, "代理报表定义：代理线下有效流水与佣金成本", "T+1 03:00 UTC", "0 3 * * *", "agent"},
	{"campaign", "活动报表", []string{"bonus_cost", "promo_roi"}, []string{"tenant", "campaign"}, "活动报表定义：优惠成本与活动 ROI", "T+1 03:30 UTC", "30 3 * * *", "promo"},
	{"risk", "风控报表", []string{"risk_hit_rate", "risk_false_positive"}, []string{"tenant", "region"}, "风控报表定义：命中率与误判率", "T+1 03:30 UTC", "30 3 * * *", "risk"},
	{"compliance", "合规报表", []string{"cs_dispute_rate", "cs_win_rate", "cs_handle_hours", "cs_sla_rate"}, []string{"tenant", "region"}, "合规报表定义：争议率/胜诉率/处理时长/SLA，与 W63 分层指标同一口径，fixture 待合流复算", "T+1 04:00 UTC", "0 4 * * *", "compliance"},
}

// W64Config 指向报告分层、admin 与可选 PII schema；全部经 pgx.Identifier.Sanitize 使用。
type W64Config struct {
	ReportSchema   string
	AdminSchema    string
	PIISchema      string
	DepositSchema  string
	WithdrawSchema string
	GameSchema     string
}

// W64Store 提供九报表、下钻、质量、代理摘要与导出请求。
type W64Store struct {
	pool     *pgxpool.Pool
	cfg      W64Config
	tables   w64Tables
	exporter W64Exporter
}

type w64Tables struct {
	reportSchema string
	adminSchema  string
	definitions  string
	dws          string
	ads          string
	dwdOrders    string
	dwdBets      string
	quality      string
	exportJobs   string
	pii          string
}

// W64Exporter 与 W0 export.Store.Request 的结构一致；W64 只构造请求，不写文件/水印。
type W64Exporter interface {
	Request(ctx context.Context, tenantID, actor, purpose, objectType string, query any, estimatedRows int) (export.Job, error)
}

// W64Scope 是服务端按身份注入的行级/列级权限，绝不从 query-param 读取。
type W64Scope struct {
	TenantID    string
	UserID      string
	AgentLine   string
	Region      string
	Permissions []string
}

// W64Meta 是报表响应的数据新鲜度与治理信息。
type W64Meta struct {
	DataUpdatedAt time.Time `json:"data_updated_at"`
	Version       int       `json:"version"`
	Doc           string    `json:"definition_doc"`
	Delay         string    `json:"data_delay"`
	RefreshedAt   string    `json:"refresh_at"`
	Owner         string    `json:"owner"`
}

// W64MetricValue 是报表中的单一指标值。
type W64MetricValue struct {
	Code        string `json:"code"`
	Value       int64  `json:"value"`
	Scale       int64  `json:"scale"`
	Dimension   string `json:"dimension,omitempty"`
	DimensionID string `json:"dimension_id,omitempty"`
	Estimated   bool   `json:"estimated,omitempty"`
}

// W64Report 是 GET /v1/admin/reports/{code} 的响应。
type W64Report struct {
	TenantID string           `json:"tenant_id"`
	Code     string           `json:"code"`
	Name     string           `json:"name"`
	Day      string           `json:"day"`
	Currency string           `json:"currency"`
	Metrics  []W64MetricValue `json:"metrics"`
	Meta     W64Meta          `json:"meta"`
}

// MetricValue 返回指定 code 的报表指标值；不存在时返回 0。
func (r W64Report) MetricValue(code string) int64 {
	for _, metric := range r.Metrics {
		if metric.Code == code {
			return metric.Value
		}
	}
	return 0
}

// W64DrilldownRow 是下钻到 DWD 层的明细；敏感列默认不返回。
type W64DrilldownRow struct {
	TenantID    string  `json:"tenant_id"`
	OrderID     string  `json:"order_id,omitempty"`
	BetID       string  `json:"bet_id,omitempty"`
	UserID      string  `json:"user_id"`
	Kind        string  `json:"kind,omitempty"`
	Currency    string  `json:"currency"`
	AmountMinor int64   `json:"amount_minor"`
	Status      int16   `json:"status"`
	OccurredAt  string  `json:"occurred_at,omitempty"`
	Phone       *string `json:"phone,omitempty"`
	IDNo        *string `json:"id_no,omitempty"`
}

// W64QualityCheck 是数据质量六维检查的一行。
type W64QualityCheck struct {
	TenantID  string `json:"tenant_id"`
	JobID     string `json:"job_id"`
	CheckType string `json:"check_type"`
	Metric    string `json:"metric"`
	Expected  string `json:"expected"`
	Actual    string `json:"actual"`
	Passed    bool   `json:"passed"`
	CheckedAt string `json:"checked_at"`
}

// W64AgentSummary 是代理视角的摘要。
type W64AgentSummary struct {
	TenantID string           `json:"tenant_id"`
	Line     string           `json:"agent_line"`
	Region   string           `json:"region"`
	Day      string           `json:"day"`
	Currency string           `json:"currency"`
	Metrics  []W64MetricValue `json:"metrics"`
}

// MetricValue 返回指定 code 的代理摘要指标值。
func (s W64AgentSummary) MetricValue(code string) int64 {
	for _, metric := range s.Metrics {
		if metric.Code == code {
			return metric.Value
		}
	}
	return 0
}

// W64ExportJob 是 GET /v1/admin/export-jobs 的只读视图。
type W64ExportJob struct {
	ID          string `json:"id"`
	TenantID    string `json:"tenant_id"`
	RequestedBy string `json:"requested_by"`
	Purpose     string `json:"purpose"`
	ObjectType  string `json:"object_type"`
	Status      int16  `json:"status"`
	CreatedAt   string `json:"created_at"`
}
