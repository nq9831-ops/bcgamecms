package support

import (
	"context"
	"errors"
	"time"

	"bcgame/internal/filestore"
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
