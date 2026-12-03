package approval

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"
)

var identifierRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// tableNames holds the schema-qualified, sanitized relations the store reads
// and writes. They are built once in NewStore so no caller input reaches SQL.
type tableNames struct {
	flows       string
	approvals   string
	steps       string
	delegations string
}

// Store persists approvals against one PostgreSQL schema.
type Store struct {
	pool     *pgxpool.Pool
	schema   string
	tables   tableNames
	cfg      Config
	audit    AuditSink
	notifier Notifier
}

// NewStore validates the schema identifier and returns a ready store.
func NewStore(pool *pgxpool.Pool, cfg Config) (*Store, error) {
	if pool == nil {
		return nil, fmt.Errorf("approval: nil pool")
	}
	if len(cfg.Schema) > 63 || !identifierRE.MatchString(cfg.Schema) {
		return nil, fmt.Errorf("approval: invalid schema identifier %q", cfg.Schema)
	}
	qualified := pgx.Identifier{cfg.Schema}.Sanitize()
	return &Store{
		pool:   pool,
		schema: cfg.Schema,
		tables: tableNames{
			flows:       qualified + ".approval_flows",
			approvals:   qualified + ".approvals",
			steps:       qualified + ".approval_steps",
			delegations: qualified + ".approval_delegations",
		},
		cfg: cfg,
	}, nil
}

// newID returns a new sortable unique identifier for approval records.
func newID() string { return ulid.Make().String() }

// Start opens an approval for (objectType, objectID) under flowCode, pinning
// the newest enabled flow version and materialising its steps.
//
// Idempotency: when a pending approval already exists for the same object and
// flow, the second value is false and the stored record (including its
// original payload) is returned untouched — a replay never overwrites it.
// The first value is always the current record, the third any error.
//
// Capacity: a flow whose "all" (会签) step names more than MaxCountersignApprovers
// approvers cannot be counted to completion by the current single-row step
// model, so Start rejects it with ADM_APPROVAL_FLOW_INVALID instead of opening an
// approval that could only ever time out.
func (s *Store) Start(ctx context.Context, tenantID, flowCode, objectType, objectID, requestedBy string, payload any) (Approval, bool, error) {
	if tenantID == "" || flowCode == "" || objectType == "" || objectID == "" || requestedBy == "" {
		return Approval{}, false, &Violation{Code: "ADM_APPROVAL_INVALID", HTTPStatus: 422, Detail: "missing required field"}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return Approval{}, false, fmt.Errorf("approval: marshal payload: %w", err)
	}
	if payload == nil {
		body = []byte("{}")
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Approval{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var existing Approval
	err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT id, tenant_id, flow_code, flow_version, object_type, object_id, status, current_step, requested_by, created_at
		FROM %s WHERE object_type=$1 AND object_id=$2 AND flow_code=$3 AND status=1`, s.tables.approvals),
		objectType, objectID, flowCode).Scan(&existing.ID, &existing.TenantID, &existing.FlowCode, &existing.FlowVersion,
		&existing.ObjectType, &existing.ObjectID, &existing.Status, &existing.CurrentStep, &existing.RequestedBy, &existing.CreatedAt)
	if err == nil {
		if existing.TenantID != tenantID {
			return Approval{}, false, &Violation{Code: "ADM_APPROVAL_NOT_FOUND", HTTPStatus: 404}
		}
		return existing, false, tx.Commit(ctx)
	}
	if err != pgx.ErrNoRows {
		return Approval{}, false, err
	}

	var version int
	var stepsRaw []byte
	var sla int
	err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT version, steps::text, sla_minutes FROM %s
		WHERE flow_code=$1 AND status=1 ORDER BY version DESC LIMIT 1`, s.tables.flows), flowCode).Scan(&version, &stepsRaw, &sla)
	if err == pgx.ErrNoRows {
		return Approval{}, false, ErrFlowNotFound
	}
	if err != nil {
		return Approval{}, false, err
	}
	var steps []FlowStep
	if err := json.Unmarshal(stepsRaw, &steps); err != nil {
		return Approval{}, false, fmt.Errorf("approval: decode flow steps: %w", err)
	}
	if len(steps) == 0 {
		return Approval{}, false, &Violation{Code: "ADM_APPROVAL_FLOW_INVALID", HTTPStatus: 422, Detail: "flow has no steps"}
	}
	for _, st := range steps {
		if st.Mode == ModeAll && len(st.Approvers) > MaxCountersignApprovers {
			return Approval{}, false, &Violation{
				Code: "ADM_APPROVAL_FLOW_INVALID", HTTPStatus: 422,
				Detail: fmt.Sprintf("step %d: countersign (all) supports at most %d approvers", st.StepNo, MaxCountersignApprovers),
			}
		}
	}

	a := Approval{
		ID: ulid.Make().String(), TenantID: tenantID, FlowCode: flowCode, FlowVersion: version,
		ObjectType: objectType, ObjectID: objectID, Status: StatusPending, CurrentStep: steps[0].StepNo,
		RequestedBy: requestedBy,
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`INSERT INTO %s
		(id,tenant_id,flow_code,flow_version,object_type,object_id,status,current_step,requested_by,payload)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::jsonb)`, s.tables.approvals),
		a.ID, a.TenantID, a.FlowCode, a.FlowVersion, a.ObjectType, a.ObjectID, a.Status, a.CurrentStep, a.RequestedBy, string(body)); err != nil {
		return Approval{}, false, err
	}
	for _, st := range steps {
		approvers, err := json.Marshal(st.Approvers)
		if err != nil {
			return Approval{}, false, err
		}
		// make_interval with an explicit int cast keeps the parameter type
		// inferable for pgx (a bare $5 in `|| ' minutes'` resolves to text).
		if _, err := tx.Exec(ctx, fmt.Sprintf(`INSERT INTO %s (approval_id,step_no,mode,approvers,sla_at)
			VALUES ($1,$2,$3,$4::jsonb, now() + make_interval(mins => $5::int))`, s.tables.steps),
			a.ID, st.StepNo, string(st.Mode), string(approvers), sla); err != nil {
			return Approval{}, false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Approval{}, false, err
	}
	if err := s.pool.QueryRow(ctx, fmt.Sprintf(`SELECT created_at FROM %s WHERE id=$1`, s.tables.approvals), a.ID).Scan(&a.CreatedAt); err != nil {
		return Approval{}, false, err
	}
	s.record(ctx, AuditEvent{TenantID: tenantID, ActorID: requestedBy, Action: "approval.start", ObjectType: objectType, ObjectID: objectID})
	return a, true, nil
}
