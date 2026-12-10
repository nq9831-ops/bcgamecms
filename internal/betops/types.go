package betops

import (
	"encoding/json"
	"time"
)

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

// Exception is one bet_exceptions row. Payload carries the machine-readable
// evidence captured when the exception was raised: the column is jsonb NOT NULL,
// so callers must always supply it (an empty object is fine, a missing one is not).
type Exception struct {
	ID         string          `json:"id"`
	TenantID   string          `json:"tenant_id"`
	BetID      *string         `json:"bet_id"`
	RoundID    *string         `json:"round_id"`
	Type       ExceptionType   `json:"type"`
	Severity   int16           `json:"severity"`
	Payload    json.RawMessage `json:"payload"`
	Status     ExceptionStatus `json:"status"`
	OwnerID    *string         `json:"owner_id"`
	Conclusion *string         `json:"conclusion"`
	CreatedAt  time.Time       `json:"created_at"`
	ClosedAt   *time.Time      `json:"closed_at"`
}

// Violation is a domain error carrying an admin-facing code and HTTP status.
type Violation struct {
	Code       string
	HTTPStatus int
	Detail     string
}

func (v *Violation) Error() string { return v.Code + ": " + v.Detail }

// ---- W55: query & exception queue types ----

type BetFilter struct {
	BetID     string
	RoundID   string
	UserID    string
	GameID    string
	TableID   string
	DeviceID  string
	ClientIP  string
	Status    int16
	From      time.Time
	To        time.Time
	MinAmount int64
	MaxAmount int64
	Limit     int
	Cursor    string
}

type BetSearchHit struct {
	ID              string          `json:"id"`
	TenantID        string          `json:"tenant_id"`
	UserID          string          `json:"user_id"`
	RoundID         string          `json:"round_id"`
	GameID          string          `json:"game_id"`
	TableID         string          `json:"table_id"`
	Currency        string          `json:"currency"`
	TotalStakeMinor int64           `json:"total_stake_minor"`
	OddsSnapshot    json.RawMessage `json:"odds_snapshot"`
	Status          int16           `json:"status"`
	Source          int16           `json:"source"`
	RuleVersion     *string         `json:"rule_version,omitempty"`
	DeviceID        *string         `json:"device_id,omitempty"`
	ClientIP        *string         `json:"client_ip,omitempty"`
	LastAdjustID    *string         `json:"last_adjust_id,omitempty"`
	PlacedAt        time.Time       `json:"placed_at"`
	SettledAt       *time.Time      `json:"settled_at,omitempty"`
}

type BetSnapshot struct {
	Bet         BetSearchHit    `json:"bet"`
	Items       []BetItem       `json:"items"`
	Odds        json.RawMessage `json:"odds_snapshot"`
	RuleVersion *string         `json:"rule_version,omitempty"`
	Missing     []string        `json:"missing,omitempty"`
}

type BetItem struct {
	BetID        string  `json:"bet_id"`
	ItemNo       int16   `json:"item_no"`
	BetType      string  `json:"bet_type"`
	Selection    string  `json:"selection"`
	StakeMinor   int64   `json:"stake_minor"`
	OddsSnapshot *string `json:"odds_snapshot,omitempty"`
	PayoutMinor  *int64  `json:"payout_minor,omitempty"`
}

type BetSearchPage struct {
	Bets       []BetSearchHit `json:"bets"`
	NextCursor string         `json:"next_cursor,omitempty"`
	HasMore    bool           `json:"has_more"`
}

type SearchHistoryRecord struct {
	ID          int64           `json:"id"`
	TenantID    string          `json:"tenant_id"`
	ActorID     string          `json:"actor_id"`
	Criteria    json.RawMessage `json:"criteria"`
	ResultCount int             `json:"result_count"`
	CreatedAt   time.Time       `json:"created_at"`
}

// ---- W56: supplement / cancel types ----

type SupplementRequest struct {
	TenantID        string `json:"tenant_id"`
	BetID           string `json:"bet_id"`
	UserID          string `json:"user_id"`
	RoundID         string `json:"round_id"`
	GameID          string `json:"game_id"`
	TableID         string `json:"table_id"`
	Currency        string `json:"currency"`
	AmountMinor     int64  `json:"amount_minor"`
	BetType         string `json:"bet_type"`
	Selection       string `json:"selection"`
	ReasonCode      string `json:"reason_code"`
	ReasonNote      string `json:"reason_note"`
	TicketID        string `json:"ticket_id"`
	OperatorID      string `json:"operator_id"`
	WalletAccountID int64  `json:"wallet_account_id"`
}

type CancelRequest struct {
	TenantID        string `json:"tenant_id"`
	BetID           string `json:"bet_id"`
	UserID          string `json:"user_id"`
	ReasonCode      string `json:"reason_code"`
	ReasonNote      string `json:"reason_note"`
	TicketID        string `json:"ticket_id"`
	OperatorID      string `json:"operator_id"`
	WalletAccountID int64  `json:"wallet_account_id"`
	StakeMinor      int64  `json:"stake_minor"`
	Currency        string `json:"currency"`
}

type BatchCancelRequest struct {
	TenantID   string          `json:"tenant_id"`
	Items      []CancelRequest `json:"items"`
	OperatorID string          `json:"operator_id"`
	ApprovedBy string          `json:"approved_by"`
}

type BatchCancelResult struct {
	Succeeded []Adjustment     `json:"succeeded"`
	Failed    []BatchItemError `json:"failed"`
}

type BatchItemError struct {
	BetID string `json:"bet_id"`
	Code  string `json:"code"`
}

// ---- W57: recalc types ----

type RecalcRequest struct {
	TenantID             string `json:"tenant_id"`
	BetID                string `json:"bet_id"`
	ReasonCode           string `json:"reason_code"`
	RuleVersion          string `json:"rule_version"`
	CorrectedPayoutMinor int64  `json:"corrected_payout_minor"`
	WalletAccountID      int64  `json:"wallet_account_id"`
	OperatorID           string `json:"operator_id"`
}

type RecalcResult struct {
	AdjustmentID string `json:"adjustment_id"`
	BetID        string `json:"bet_id"`
	OldPayout    int64  `json:"old_payout_minor"`
	NewPayout    int64  `json:"new_payout_minor"`
	Diff         int64  `json:"diff_minor"`
	NoChange     bool   `json:"no_change"`
	Shorted      bool   `json:"shorted"`
}

type BatchRecalcRequest struct {
	TenantID    string `json:"tenant_id"`
	RoundID     string `json:"round_id"`
	ReasonCode  string `json:"reason_code"`
	RuleVersion string `json:"rule_version"`
	OperatorID  string `json:"operator_id"`
	BatchID     string `json:"batch_id"`
}

type BatchRecalcProgress struct {
	BatchID     string `json:"batch_id"`
	TenantID    string `json:"tenant_id"`
	RoundID     string `json:"round_id"`
	ReasonCode  string `json:"reason_code"`
	RuleVersion string `json:"rule_version"`
	LastBetID   string `json:"last_bet_id"`
	Processed   int    `json:"processed"`
	Canceled    bool   `json:"canceled"`
	Done        bool   `json:"done"`
	UpdatedAt   string `json:"updated_at"`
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
