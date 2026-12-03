package approval

import (
	"errors"
	"time"
)

// Status is the lifecycle state of an approval record, mirroring the
// smallint values stored in approvals.status.
type Status int16

const (
	StatusPending   Status = 1
	StatusApproved  Status = 2
	StatusRejected  Status = 3
	StatusWithdrawn Status = 4
	StatusTimeout   Status = 5
)

// StepMode declares how a step's approvers must act.
type StepMode string

const (
	ModeAny StepMode = "any"
	ModeAll StepMode = "all"
)

// MaxCountersignApprovers bounds how many approvers an "all" (会签) step may
// carry. approval_steps records a single acted_by/action per step, so the
// completion check can only count 0 or 1 prior approvals: a step with three or
// more approvers could never be recognised as complete and would end as
// StatusTimeout after everyone had legitimately approved. The limit is enforced
// at Start and at AddApprover so the unsupported shape is rejected loudly
// instead of deadlocking. A per-approver action ledger (admin migration 008+)
// lifts this bound without changing any caller's contract.
const MaxCountersignApprovers = 2

// FlowStep is one step of an approval_flows.steps document.
type FlowStep struct {
	StepNo    int16    `json:"step_no"`
	Mode      StepMode `json:"mode"`
	Approvers []string `json:"approvers"`
}

// Approval is a single approval instance. FlowVersion and the materialised
// approval_steps rows are frozen at Start time.
type Approval struct {
	ID          string    `json:"id"`
	TenantID    string    `json:"tenant_id"`
	FlowCode    string    `json:"flow_code"`
	FlowVersion int       `json:"flow_version"`
	ObjectType  string    `json:"object_type"`
	ObjectID    string    `json:"object_id"`
	Status      Status    `json:"status"`
	CurrentStep int16     `json:"current_step"`
	RequestedBy string    `json:"requested_by"`
	CreatedAt   time.Time `json:"created_at"`
}

// Config configures a Store.
type Config struct {
	Schema        string
	EscalateAfter time.Duration
}

// Violation is a business-rule rejection carried with an HTTP status so the
// admin layer can map it to a response without inspecting error strings.
type Violation struct {
	Code       string
	HTTPStatus int
	Detail     string
}

func (v *Violation) Error() string { return v.Code }

func (v *Violation) Message() string {
	if v.Detail != "" {
		return v.Detail
	}
	return v.Code
}

// ErrFlowNotFound is returned when no enabled flow matches the requested code.
var ErrFlowNotFound = errors.New("approval: flow not found")
