package betops

import "time"

type AdjustmentType string

const (
	AdjustSupplement AdjustmentType = "supplement"
	AdjustCancel     AdjustmentType = "cancel"
	AdjustVoid       AdjustmentType = "void"
	AdjustRecalc     AdjustmentType = "recalc"
)

type AdjustmentStatus int16

const (
	AdjustmentPending  AdjustmentStatus = 1
	AdjustmentExecuted AdjustmentStatus = 2
	AdjustmentRejected AdjustmentStatus = 3
)

type ExceptionStatus int16

const (
	ExceptionOpen       ExceptionStatus = 1
	ExceptionInProgress ExceptionStatus = 2
	ExceptionClosed     ExceptionStatus = 3
)

type ExceptionType string

const (
	ExceptionTimeout          ExceptionType = "timeout"
	ExceptionDuplicate        ExceptionType = "duplicate"
	ExceptionLimit            ExceptionType = "limit"
	ExceptionSettleFailed     ExceptionType = "settle_failed"
	ExceptionLateResult       ExceptionType = "late_result"
	ExceptionRollbackFailed   ExceptionType = "rollback_failed"
	ExceptionProviderMismatch ExceptionType = "provider_mismatch"
	ExceptionOther            ExceptionType = "other"
)

type Adjustment struct {
	ID            string           `json:"id"`
	TenantID      string           `json:"tenant_id"`
	BetID         string           `json:"bet_id"`
	AdjustSeq     int16            `json:"adjust_seq"`
	Type          AdjustmentType   `json:"type"`
	ReasonCode    string           `json:"reason_code"`
	ReasonNote    string           `json:"reason_note"`
	BeforeAmount  *int64           `json:"before_amount"`
	AfterAmount   *int64           `json:"after_amount"`
	DiffMinor     *int64           `json:"diff_minor"`
	JournalNo     *string          `json:"journal_no"`
	Status        AdjustmentStatus `json:"status"`
	RequestedBy   string           `json:"requested_by"`
	ApprovedAt    *time.Time       `json:"approved_at"`
	RelatedTicket *string          `json:"related_ticket"`
	CreatedAt     time.Time        `json:"created_at"`
	ExecutedAt    *time.Time       `json:"executed_at"`
}

type Exception struct {
	ID         string          `json:"id"`
	TenantID   string          `json:"tenant_id"`
	BetID      *string         `json:"bet_id"`
	RoundID    *string         `json:"round_id"`
	Type       ExceptionType   `json:"type"`
	Severity   int16           `json:"severity"`
	Status     ExceptionStatus `json:"status"`
	OwnerID    *string         `json:"owner_id"`
	Conclusion *string         `json:"conclusion"`
	CreatedAt  time.Time       `json:"created_at"`
	ClosedAt   *time.Time      `json:"closed_at"`
}

type Config struct {
	Schema             string
	LedgerSchema       string
	QueryMaxRangeDays  int
	ExportMaxRows      int
	SupplementMaxMinor int64
	DualMinMinor       int64
	RecalcBatchSize    int
	ExceptionSLAHours  int
	AutoAlertCount     int
}
