package support

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"bcgame/internal/filestore"
	"bcgame/internal/notify"
)

// FileInfo is re-exported so tests and callers can provide a filestore implementation
// without importing the storage package directly.
type FileInfo = filestore.FileInfo

const (
	SessionStatusQueued       int16 = 1
	SessionStatusActive       int16 = 2
	SessionStatusTransferring int16 = 3
	SessionStatusClosed       int16 = 4
	SessionStatusExpired      int16 = 5

	AgentStatusOnline  int16 = 1
	AgentStatusBusy    int16 = 2
	AgentStatusBreak   int16 = 3
	AgentStatusOffline int16 = 4

	SenderUser   int16 = 1
	SenderAgent  int16 = 2
	SenderBot    int16 = 3
	SenderSystem int16 = 4

	ActorUser   int16 = 1
	ActorAgent  int16 = 2
	ActorSystem int16 = 3

	StrategyRoundRobin    = "round_robin"
	StrategyLeastSessions = "least_sessions"
	StrategySkillMatch    = "skill_match"
)

var (
	ErrSessionNotFound  = errors.New("support: session not found")
	ErrAgentNotFound    = errors.New("support: agent not found")
	ErrNoAgentAvailable = errors.New("support: no agent available")
	ErrSessionConflict  = errors.New("support: session state conflict")
	ErrGuestForbidden   = errors.New("support: guest operation forbidden")
	ErrSSEGone          = errors.New("support: SSE resume window expired")
	ErrUnauthorized     = errors.New("support: unauthorized")
)

// Session is the public projection of support_sessions.
type Session struct {
	ID               string         `json:"id"`
	TenantID         string         `json:"tenant_id"`
	UserID           *string        `json:"user_id"`
	GuestToken       string         `json:"guest_token,omitempty"`
	Channel          string         `json:"channel"`
	SkillGroup       *string        `json:"skill_group"`
	AgentID          *string        `json:"agent_id"`
	Status           int16          `json:"status"`
	QueueEstimateSec int            `json:"queue_estimate_sec"`
	Escalated        bool           `json:"escalated"`
	NeedsQA          bool           `json:"needs_qa"`
	Rating           *int16         `json:"rating"`
	RatingTags       []string       `json:"rating_tags"`
	TransferContext  map[string]any `json:"transfer_context,omitempty"`
	CreatedAt        time.Time      `json:"created_at"`
	StartedAt        *time.Time     `json:"started_at,omitempty"`
	EndedAt          *time.Time     `json:"ended_at,omitempty"`
}

// ChatMessage is a single SSE-visible support message.
type ChatMessage struct {
	ID          int64     `json:"id"`
	SessionID   string    `json:"session_id"`
	SenderType  int16     `json:"sender_type"`
	SenderID    *string   `json:"sender_id"`
	ContentType string    `json:"content_type"`
	Content     string    `json:"content,omitempty"`
	FileID      string    `json:"file_id,omitempty"`
	PreviewURL  string    `json:"preview_url,omitempty"`
	CreatedAt   time.Time `json:"created_at"`

	Risks []SensitiveHit `json:"risks,omitempty"`
}

// Agent describes a support agent and its current load.
type Agent struct {
	TenantID       string     `json:"tenant_id"`
	AgentID        string     `json:"agent_id"`
	Status         int16      `json:"status"`
	SkillGroups    []string   `json:"skill_groups"`
	MaxSessions    int        `json:"max_sessions"`
	LastSeenAt     *time.Time `json:"last_seen_at,omitempty"`
	ActiveSessions int        `json:"active_sessions"`
}

// TicketRequest is produced when a queue expires or has no agent; W61 persists it.
type TicketRequest struct {
	TenantID    string  `json:"tenant_id"`
	UserID      *string `json:"user_id"`
	SessionID   string  `json:"session_id"`
	Channel     string  `json:"channel"`
	SkillGroup  string  `json:"skill_group,omitempty"`
	Subject     string  `json:"subject"`
	Description string  `json:"description"`
}

// SensitiveHit is a detected risk on a message.
type SensitiveHit struct {
	Kind    string `json:"kind"`
	Keyword string `json:"keyword"`
	Action  string `json:"action"`
}

// SessionAlert is a persisted escalation or social-engineering warning.
type SessionAlert struct {
	ID            int64     `json:"id"`
	TenantID      string    `json:"tenant_id"`
	SessionID     string    `json:"session_id"`
	MessageID     int64     `json:"message_id,omitempty"`
	Kind          string    `json:"kind"`
	Keyword       string    `json:"keyword,omitempty"`
	Severity      int16     `json:"severity"`
	Detail        string    `json:"detail,omitempty"`
	FalsePositive bool      `json:"false_positive"`
	CreatedAt     time.Time `json:"created_at"`
}

// QuickReply is a canned response with a variable whitelist.
type QuickReply struct {
	ID        string   `json:"id"`
	TenantID  string   `json:"tenant_id"`
	Title     string   `json:"title"`
	Body      string   `json:"body"`
	Variables []string `json:"variables"`
	SortOrder int      `json:"sort_order"`
}

type agentIdentityKey struct{}

// AgentIdentity is the operator identity set by the gateway auth middleware.
type AgentIdentity struct {
	TenantID string
	AgentID  string
}

// WithAgentContext stores the authenticated agent identity in ctx.
func WithAgentContext(ctx context.Context, tenantID, agentID string) context.Context {
	return context.WithValue(ctx, agentIdentityKey{}, AgentIdentity{TenantID: tenantID, AgentID: agentID})
}

// AgentFromContext returns the authenticated agent identity.
func AgentFromContext(ctx context.Context) (AgentIdentity, bool) {
	id, ok := ctx.Value(agentIdentityKey{}).(AgentIdentity)
	return id, ok && id.TenantID != "" && id.AgentID != ""
}

type sessionIdentity struct {
	tenantID string
	userID   string
	guest    string
	agentID  string
}

// Ticket statuses. Status 1-4 keep the legacy admin API meaning of status 3
// (resolved) and 4 (closed); the W61 service reconciles legacy rows through
// canonicalStatus so the seven-state model can coexist without a data rewrite.
const (
	StatusOpen        = 1
	StatusInProgress  = 2
	StatusPendingUser = 3
	StatusResolved    = 4
	StatusClosed      = 5
	StatusEscalated   = 6
	StatusReopened    = 7
)

const (
	PriorityP0 = 0
	PriorityP1 = 1
	PriorityP2 = 2
	PriorityP3 = 3
)

const (
	TicketEventAssign    = "assign"
	TicketEventStatus    = "status"
	TicketEventEscalate  = "escalate"
	TicketEventAttach    = "attach"
	TicketEventDetach    = "detach"
	TicketEventReopen    = "reopen"
	TicketEventAutoClose = "auto_close"
)

const (
	FAQStatusDraft   = 0
	FAQStatusActive  = 1
	FAQStatusExpired = 2
)

const PermissionKYCFull = "kyc.read.full"

var (
	ErrInvalidInput  = errors.New("invalid input")
	ErrNotFound      = errors.New("ticket not found")
	ErrForbidden     = errors.New("forbidden")
	ErrConflict      = errors.New("invalid ticket state transition")
	ErrReopenExpired = errors.New("ticket reopen window expired")
)

// Config carries W61 tunables. Defaults mirror design-doc config keys.
type Config struct {
	SLAP0FirstMinutes    int
	SLAP1FirstMinutes    int
	SLAP2FirstMinutes    int
	SLAP3FirstMinutes    int
	SLAResolveHours      map[int]int
	AutoCloseDays        int
	ReopenDays           int
	LowSatisfactionScore int
	ExportAlertRows      int
	Calendar             WorkCalendar
	Synonyms             map[string][]string
}

func DefaultConfig() Config {
	return Config{
		SLAP0FirstMinutes:    5,
		SLAP1FirstMinutes:    15,
		SLAP2FirstMinutes:    60,
		SLAP3FirstMinutes:    240,
		SLAResolveHours:      map[int]int{PriorityP0: 1, PriorityP1: 4, PriorityP2: 24, PriorityP3: 72},
		AutoCloseDays:        3,
		ReopenDays:           7,
		LowSatisfactionScore: 2,
		ExportAlertRows:      10000,
		Calendar: WorkCalendar{
			Location:  time.UTC,
			WorkStart: 9 * 60,
			WorkEnd:   18 * 60,
			Workdays: map[time.Weekday]bool{
				time.Monday: true, time.Tuesday: true, time.Wednesday: true,
				time.Thursday: true, time.Friday: true,
			},
		},
		Synonyms: map[string][]string{
			"充值": {"存款", "存钱", "top up"},
			"提现": {"取款", "withdraw"},
			"注单": {"投注", "bet"},
		},
	}
}

func (c Config) withDefaults() Config {
	defaults := DefaultConfig()
	if c.SLAP0FirstMinutes <= 0 {
		c.SLAP0FirstMinutes = defaults.SLAP0FirstMinutes
	}
	if c.SLAP1FirstMinutes <= 0 {
		c.SLAP1FirstMinutes = defaults.SLAP1FirstMinutes
	}
	if c.SLAP2FirstMinutes <= 0 {
		c.SLAP2FirstMinutes = defaults.SLAP2FirstMinutes
	}
	if c.SLAP3FirstMinutes <= 0 {
		c.SLAP3FirstMinutes = defaults.SLAP3FirstMinutes
	}
	if len(c.SLAResolveHours) == 0 {
		c.SLAResolveHours = defaults.SLAResolveHours
	}
	if c.AutoCloseDays <= 0 {
		c.AutoCloseDays = defaults.AutoCloseDays
	}
	if c.ReopenDays <= 0 {
		c.ReopenDays = defaults.ReopenDays
	}
	if c.LowSatisfactionScore <= 0 {
		c.LowSatisfactionScore = defaults.LowSatisfactionScore
	}
	if c.ExportAlertRows <= 0 {
		c.ExportAlertRows = defaults.ExportAlertRows
	}
	if c.Calendar.Location == nil {
		c.Calendar.Location = defaults.Calendar.Location
	}
	if c.Calendar.WorkStart == 0 && c.Calendar.WorkEnd == 0 {
		c.Calendar.WorkStart = defaults.Calendar.WorkStart
		c.Calendar.WorkEnd = defaults.Calendar.WorkEnd
	}
	if len(c.Calendar.Workdays) == 0 {
		c.Calendar.Workdays = defaults.Calendar.Workdays
	}
	if c.Synonyms == nil {
		c.Synonyms = defaults.Synonyms
	}
	return c
}

func (c Config) firstResponseMinutes(priority int) int {
	switch priority {
	case PriorityP0:
		return c.SLAP0FirstMinutes
	case PriorityP1:
		return c.SLAP1FirstMinutes
	case PriorityP2:
		return c.SLAP2FirstMinutes
	default:
		return c.SLAP3FirstMinutes
	}
}

func (c Config) resolveMinutes(priority int) int {
	hours := c.SLAResolveHours[priority]
	if hours <= 0 {
		hours = c.SLAResolveHours[PriorityP3]
	}
	return hours * 60
}

// WorkCalendar computes deadlines in business minutes, skipping weekends and
// date-keyed holidays. WorkStart/WorkEnd are minutes from midnight.
type WorkCalendar struct {
	Location  *time.Location
	WorkStart int
	WorkEnd   int
	Workdays  map[time.Weekday]bool
	Holidays  map[string]bool
}

func (c WorkCalendar) AddBusinessMinutes(start time.Time, minutes int) time.Time {
	loc := c.Location
	if loc == nil {
		loc = time.UTC
	}
	workStart, workEnd := c.WorkStart, c.WorkEnd
	if workEnd <= workStart {
		workStart, workEnd = 9*60, 18*60
	}
	workdays := c.Workdays
	if len(workdays) == 0 {
		workdays = map[time.Weekday]bool{
			time.Monday: true, time.Tuesday: true, time.Wednesday: true,
			time.Thursday: true, time.Friday: true,
		}
	}
	dayKey := func(t time.Time) string { return t.In(loc).Format("2006-01-02") }
	nextWorkStart := func(day time.Time) time.Time {
		for {
			day = time.Date(day.Year(), day.Month(), day.Day()+1, 0, 0, 0, 0, loc)
			if workdays[day.Weekday()] && !c.Holidays[dayKey(day)] {
				return time.Date(day.Year(), day.Month(), day.Day(), 0, workStart, 0, 0, loc)
			}
		}
	}

	cursor := start.In(loc)
	if !workdays[cursor.Weekday()] || c.Holidays[dayKey(cursor)] {
		cursor = nextWorkStart(cursor)
	} else {
		minuteOfDay := cursor.Hour()*60 + cursor.Minute()
		if minuteOfDay < workStart {
			cursor = time.Date(cursor.Year(), cursor.Month(), cursor.Day(), 0, workStart, 0, 0, loc)
		} else if minuteOfDay >= workEnd {
			cursor = nextWorkStart(cursor)
		}
	}
	for minutes > 0 {
		end := time.Date(cursor.Year(), cursor.Month(), cursor.Day(), 0, workEnd, 0, 0, loc)
		available := int(end.Sub(cursor) / time.Minute)
		if minutes <= available {
			return cursor.Add(time.Duration(minutes) * time.Minute)
		}
		minutes -= available
		cursor = nextWorkStart(cursor)
	}
	return cursor
}

// TicketInput is the W61 create payload. Priority 0 is downgraded to P1 for
// user-created tickets; P0 must be assigned by staff through the escalation
// path.
type TicketInput struct {
	Type        string `json:"type"`
	Priority    int    `json:"priority"`
	Subject     string `json:"subject"`
	Description string `json:"description"`
	RelatedType string `json:"related_type"`
	RelatedID   string `json:"related_id"`
	SkillGroup  string `json:"skill_group"`
	Locale      string `json:"locale"`
}

type TicketDetail struct {
	ID                 string        `json:"id"`
	TicketNo           string        `json:"ticket_no"`
	TenantID           string        `json:"tenant_id"`
	UserID             string        `json:"user_id"`
	Type               string        `json:"type"`
	Status             int           `json:"status"`
	Priority           int           `json:"priority"`
	Subject            string        `json:"subject"`
	Description        string        `json:"description"`
	AssigneeID         string        `json:"assignee_id"`
	SkillGroup         string        `json:"skill_group"`
	RelatedType        string        `json:"related_type"`
	RelatedID          string        `json:"related_id"`
	SLAFirstResponseAt *time.Time    `json:"sla_first_response_at"`
	SLAResolveAt       *time.Time    `json:"sla_resolve_at"`
	FirstResponseAt    *time.Time    `json:"first_response_at"`
	ResolvedAt         *time.Time    `json:"resolved_at"`
	ClosedAt           *time.Time    `json:"closed_at"`
	ReopenedAt         *time.Time    `json:"reopened_at"`
	Satisfaction       *int          `json:"satisfaction"`
	CreatedAt          time.Time     `json:"created_at"`
	UpdatedAt          time.Time     `json:"updated_at"`
	Messages           []MessageView `json:"messages,omitempty"`
	PriorityDowngraded bool          `json:"priority_downgraded,omitempty"`
	Notice             string        `json:"notice,omitempty"`
}

type MessageView struct {
	ID         int64     `json:"id"`
	TicketID   string    `json:"ticket_id"`
	SenderType int       `json:"sender_type"`
	SenderID   *string   `json:"sender_id"`
	Body       string    `json:"body"`
	IsInternal bool      `json:"is_internal"`
	CreatedAt  time.Time `json:"created_at"`
}

type TicketPage struct {
	Items      []TicketDetail `json:"items"`
	NextCursor string         `json:"next_cursor"`
}

type SLABreach struct {
	TicketID        string    `json:"ticket_id"`
	TenantID        string    `json:"tenant_id"`
	Kind            string    `json:"kind"`
	DueAt           time.Time `json:"due_at"`
	EscalationLevel int       `json:"escalation_level"`
}

type TicketNotice struct {
	Topic    string         `json:"topic"`
	TenantID string         `json:"tenant_id"`
	TicketID string         `json:"ticket_id"`
	ActorID  string         `json:"actor_id"`
	Reason   string         `json:"reason"`
	Locale   string         `json:"locale"`
	Payload  map[string]any `json:"payload,omitempty"`
}

type Notifier interface {
	Notify(context.Context, TicketNotice) error
}

type BotDataProvider interface {
	GetBalance(ctx context.Context, tenantID, userID string) (minor int64, currency string, err error)
	GetOrderStatus(ctx context.Context, tenantID, userID, orderID string) (string, error)
	GetBetStatus(ctx context.Context, tenantID, userID, betID string) (string, error)
}

type AgentAvailability interface {
	Available(ctx context.Context, tenantID, skillGroup string) (agentID string, ok bool, err error)
}

type BotQueryResult struct {
	Kind     string `json:"kind"`
	Minor    int64  `json:"minor,omitempty"`
	Currency string `json:"currency,omitempty"`
	Status   string `json:"status,omitempty"`
}

type BotHandoff struct {
	AgentID  string `json:"agent_id,omitempty"`
	TicketID string `json:"ticket_id,omitempty"`
}

type PermissionChecker interface {
	HasPermission(ctx context.Context, actorID, permission string) bool
}

type OTPVerifier interface {
	VerifyOTP(ctx context.Context, actorID, otp string) bool
}

type FullDocumentReader interface {
	ReadFullDocument(ctx context.Context, tenantID, documentID string) (string, error)
}

type FAQInput struct {
	Category    string
	Slug        string
	TitleI18n   map[string]string
	BodyI18n    map[string]string
	Keywords    []string
	Status      int
	PublishedAt *time.Time
	ExpiresAt   *time.Time
	SortOrder   int
}

type FAQArticle struct {
	ID          string            `json:"id"`
	TenantID    string            `json:"tenant_id"`
	Category    string            `json:"category"`
	Slug        string            `json:"slug"`
	Title       string            `json:"title"`
	Body        string            `json:"body"`
	Locale      string            `json:"locale"`
	TitleI18n   map[string]string `json:"title_i18n,omitempty"`
	BodyI18n    map[string]string `json:"body_i18n,omitempty"`
	Keywords    []string          `json:"keywords,omitempty"`
	Status      int               `json:"status"`
	PublishedAt *time.Time        `json:"published_at,omitempty"`
	ExpiresAt   *time.Time        `json:"expires_at,omitempty"`
	SortOrder   int               `json:"sort_order"`
}

type FAQSearchResult struct {
	Items           []FAQArticle `json:"items"`
	RecommendTicket bool         `json:"recommend_ticket"`
	Notice          string       `json:"notice,omitempty"`
}

func validRelatedType(value string) bool {
	switch value {
	case "user", "order", "bet", "withdrawal", "session":
		return true
	default:
		return false
	}
}

func normalizeLocale(locale string) string {
	locale = strings.TrimSpace(locale)
	if locale == "" {
		return "zh-CN"
	}
	return locale
}

func localizedValue(values map[string]string, locale string) (string, string) {
	for _, key := range []string{locale} {
		if value, ok := values[key]; ok && strings.TrimSpace(value) != "" {
			return value, key
		}
	}
	if idx := strings.Index(locale, "-"); idx > 0 {
		if value, ok := values[locale[:idx]]; ok && strings.TrimSpace(value) != "" {
			return value, locale[:idx]
		}
	}
	if value, ok := values["en-US"]; ok && strings.TrimSpace(value) != "" {
		return value, "en-US"
	}
	for key, value := range values {
		if strings.TrimSpace(value) != "" {
			return value, key
		}
	}
	return fmt.Sprintf("(%s)", locale), locale
}

// Dispute categories mirror the CS-030 intake types. Only these three
// categories are accepted; "other" belongs to the ordinary ticket flow.
const (
	DisputeBet   = "bet"
	DisputeFund  = "fund"
	DisputePromo = "promo"
)

// Dispute lifecycle values stored in cs_disputes.status.
const (
	DisputeStatusReceived  int16 = 1
	DisputeStatusEvidence  int16 = 2
	DisputeStatusDecided   int16 = 3
	DisputeStatusEscalated int16 = 4
	DisputeStatusAppealed  int16 = 5
	DisputeStatusReviewed  int16 = 6
)

// Dispute decisions. Refund, supplement and reject are executed only after
// the W0 approval centre has approved cs.dispute_refund.
const (
	DecisionRefund     = "refund"
	DecisionSupplement = "supplement"
	DecisionReject     = "reject"
)

// DisputeFlowCode is the frozen W0 approval flow for CS dispute money actions.
const DisputeFlowCode = "cs.dispute_refund"

// DefaultDisputeWindowDays implements cs.dispute.window_days.
const DefaultDisputeWindowDays = 30

const (
	ApprovalStatusPending  int16 = 1
	ApprovalStatusApproved int16 = 2
)

var (
	ErrDisputeNotFound       = errors.New("support: dispute not found")
	ErrDisputeOutOfWindow    = errors.New("support: dispute outside 30-day acceptance window")
	ErrDisputeInvalid        = errors.New("support: invalid dispute request")
	ErrApprovalRequired      = errors.New("support: approved cs.dispute_refund required")
	ErrSecondAppeal          = errors.New("support: only one appeal is allowed")
	ErrAppealNotFound        = errors.New("support: appeal not found")
	ErrAppealReviewer        = errors.New("support: original handler cannot review appeal")
	ErrAppealNoteRequired    = errors.New("support: uphold requires an explanation")
	ErrAppealAlreadyReviewed = errors.New("support: appeal already reviewed")
)

// Dispute is the dispute record returned by the service and HTTP layer.
type Dispute struct {
	ID               string     `json:"id"`
	TenantID         string     `json:"tenant_id"`
	TicketID         string     `json:"ticket_id"`
	UserID           string     `json:"user_id"`
	Category         string     `json:"category"`
	Subject          string     `json:"subject"`
	Description      string     `json:"description"`
	RelatedID        string     `json:"related_id,omitempty"`
	IncidentAt       time.Time  `json:"incident_at"`
	AmountMinor      int64      `json:"amount_minor"`
	Currency         string     `json:"currency"`
	Status           int16      `json:"status"`
	Decision         string     `json:"decision,omitempty"`
	DecisionReason   string     `json:"decision_reason,omitempty"`
	ApprovalID       string     `json:"approval_id,omitempty"`
	EscalationReason string     `json:"escalation_reason,omitempty"`
	CreatedBy        string     `json:"created_by"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	ResolvedAt       *time.Time `json:"resolved_at,omitempty"`
}

// DisputeAcceptRequest is the whitelisted intake payload. IncidentAt, not
// creation time, decides whether the 30-day policy window applies.
type DisputeAcceptRequest struct {
	TenantID    string     `json:"tenant_id"`
	UserID      string     `json:"user_id"`
	Category    string     `json:"category"`
	Subject     string     `json:"subject"`
	Description string     `json:"description"`
	RelatedID   string     `json:"related_id,omitempty"`
	TicketID    string     `json:"ticket_id,omitempty"`
	IncidentAt  *time.Time `json:"incident_at,omitempty"`
	AmountMinor int64      `json:"amount_minor,omitempty"`
	Currency    string     `json:"currency,omitempty"`
	CreatedBy   string     `json:"created_by"`
}

// DisputeDecisionRequest records a ruling and requests the money approval.
type DisputeDecisionRequest struct {
	TenantID  string `json:"tenant_id"`
	DisputeID string `json:"-"`
	Decision  string `json:"decision"`
	Reason    string `json:"reason"`
	Actor     string `json:"actor"`
}

// DisputeExecutionRequest deliberately has no balance/ledger fields: the
// server rejects unknown fields, so a client cannot inject ledger entries.
type DisputeExecutionRequest struct {
	TenantID   string `json:"tenant_id"`
	ApprovalID string `json:"approval_id"`
	Actor      string `json:"actor"`
}

// DisputeAppealRequest is filed once by the disputing user.
type DisputeAppealRequest struct {
	TenantID  string `json:"tenant_id"`
	DisputeID string `json:"-"`
	UserID    string `json:"user_id"`
	Reason    string `json:"reason"`
}

// AppealReviewRequest is handled by a supervisor/compliance reviewer.
type AppealReviewRequest struct {
	TenantID   string `json:"tenant_id"`
	AppealID   string `json:"-"`
	ReviewerID string `json:"reviewer_id"`
	Outcome    string `json:"outcome"`
	Note       string `json:"note"`
}

const (
	AppealPending    int16 = 1
	AppealUpheld     int16 = 2
	AppealOverturned int16 = 3
)

const (
	AppealOutcomeUpheld     = "uphold"
	AppealOutcomeOverturned = "overturn"
)

// Appeal is a single (one-shot) appeal record.
type Appeal struct {
	ID         string     `json:"id"`
	TenantID   string     `json:"tenant_id"`
	DisputeID  string     `json:"dispute_id"`
	UserID     string     `json:"user_id"`
	Reason     string     `json:"reason"`
	Status     int16      `json:"status"`
	ReviewerID string     `json:"reviewer_id,omitempty"`
	ReviewNote string     `json:"review_note,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	ReviewedAt *time.Time `json:"reviewed_at,omitempty"`
}

// DisputeStats is the aggregate view consumed by W63/W64; it does not write
// any report table.
type DisputeStats struct {
	TenantID         string    `json:"tenant_id"`
	From             time.Time `json:"from"`
	To               time.Time `json:"to"`
	TotalTickets     int       `json:"total_tickets"`
	TotalDisputes    int       `json:"total_disputes"`
	DisputeRate      float64   `json:"dispute_rate"`
	Decided          int       `json:"decided"`
	Won              int       `json:"won"`
	WinRate          float64   `json:"win_rate"`
	AvgHandlingHours float64   `json:"avg_handling_hours"`
}

// RefundApprovalRequest is the complete money-action payload handed to the W0
// approval centre. It contains no ledger entries and no balance mutation
// fields; execution remains with BOB/withdraw after approval.
type RefundApprovalRequest struct {
	TenantID    string `json:"tenant_id"`
	FlowCode    string `json:"flow_code"`
	DisputeID   string `json:"dispute_id"`
	TicketID    string `json:"ticket_id"`
	UserID      string `json:"user_id"`
	Decision    string `json:"decision"`
	AmountMinor int64  `json:"amount_minor"`
	Currency    string `json:"currency"`
	Reason      string `json:"reason"`
	RequestedBy string `json:"requested_by"`
}

// ApprovalRecord is the minimal view of an approval needed to decide whether
// a CS operator may proceed. Composition wires this to approval.Store.
type ApprovalRecord struct {
	ID     string `json:"id"`
	Status int16  `json:"status"`
}

// ApprovalRequester is injected by the composition layer; support never
// imports ledger or mutates a balance itself.
type ApprovalRequester interface {
	Request(ctx context.Context, req RefundApprovalRequest) (ApprovalRecord, error)
	Status(ctx context.Context, approvalID string) (ApprovalRecord, error)
}

// DisputeDeps carries all cross-domain read/write adapters. Nil adapters are
// opt-in disabled: evidence is reported as missing, notifications degrade.
type DisputeDeps struct {
	Evidence   EvidenceSource
	Approvals  ApprovalRequester
	Notifier   notify.Sender
	InApp      notify.Sender
	WindowDays int
}
