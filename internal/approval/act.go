package approval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// Act records an approve/reject decision from actor on the current step of
// approvalID. Semantics:
//
//   - steps are serial: only the current step's approvers may act
//     (ADM_APPROVAL_NOT_APPROVER otherwise);
//   - mode "any" (或签): one approval closes the step;
//     mode "all" (会签): every approver must approve, and an "all" step is
//     capped at MaxCountersignApprovers approvers (enforced by Start and
//     AddApprover, since only two approvals are countable per step row);
//   - a rejection closes the whole approval immediately and requires a
//     comment (ADM_APPROVAL_COMMENT_REQUIRED otherwise);
//   - the requester may never act (ADM_APPROVAL_SELF_REVIEW);
//   - an actor who already acted on the step may not act again
//     (ADM_APPROVAL_STATE_INVALID).
func (s *Store) Act(ctx context.Context, tenantID, approvalID, actor string, approve bool, comment string) (Approval, error) {
	if actor == "" {
		return Approval{}, &Violation{Code: "ADM_APPROVAL_INVALID", HTTPStatus: 422, Detail: "missing actor"}
	}
	if !approve && comment == "" {
		return Approval{}, &Violation{Code: "ADM_APPROVAL_COMMENT_REQUIRED", HTTPStatus: 422, Detail: "rejection requires comment"}
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Approval{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var a Approval
	var payload []byte
	err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT id, tenant_id, flow_code, flow_version, object_type, object_id, status, current_step, requested_by, created_at, payload::text
		FROM %s WHERE id=$1 AND tenant_id=$2 FOR UPDATE`, s.tables.approvals), approvalID, tenantID).
		Scan(&a.ID, &a.TenantID, &a.FlowCode, &a.FlowVersion, &a.ObjectType, &a.ObjectID, &a.Status, &a.CurrentStep, &a.RequestedBy, &a.CreatedAt, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return Approval{}, &Violation{Code: "ADM_APPROVAL_NOT_FOUND", HTTPStatus: 404}
	}
	if err != nil {
		return Approval{}, err
	}
	if a.Status != StatusPending {
		return Approval{}, &Violation{Code: "ADM_APPROVAL_STATE_INVALID", HTTPStatus: 409, Detail: "approval is not pending"}
	}
	if a.RequestedBy == actor {
		return Approval{}, &Violation{Code: "ADM_APPROVAL_SELF_REVIEW", HTTPStatus: 403, Detail: "requester cannot approve"}
	}

	var stepID int64
	var mode string
	var approversRaw []byte
	var actedCount int
	err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT id, mode, approvers::text,
		CASE WHEN acted_by IS NOT NULL AND action='approve' THEN 1 ELSE 0 END
		FROM %s WHERE approval_id=$1 AND step_no=$2 FOR UPDATE`, s.tables.steps), approvalID, a.CurrentStep).
		Scan(&stepID, &mode, &approversRaw, &actedCount)
	if errors.Is(err, pgx.ErrNoRows) {
		return Approval{}, &Violation{Code: "ADM_APPROVAL_STATE_INVALID", HTTPStatus: 409, Detail: "current step missing"}
	}
	if err != nil {
		return Approval{}, err
	}
	var approvers []string
	if err := json.Unmarshal(approversRaw, &approvers); err != nil {
		return Approval{}, err
	}
	if !containsString(approvers, actor) {
		return Approval{}, &Violation{Code: "ADM_APPROVAL_NOT_APPROVER", HTTPStatus: 403, Detail: "actor is not an approver of current step"}
	}
	var already bool
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT EXISTS(SELECT 1 FROM %s WHERE id=$1 AND acted_by=$2)`, s.tables.steps), stepID, actor).Scan(&already); err != nil {
		return Approval{}, err
	}
	if already {
		return Approval{}, &Violation{Code: "ADM_APPROVAL_STATE_INVALID", HTTPStatus: 409, Detail: "actor already acted on this step"}
	}

	action := "approve"
	if !approve {
		action = "reject"
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET acted_by=$1, action=$2, comment=$3, acted_at=now(), status=$4 WHERE id=$5`,
		s.tables.steps), actor, action, comment, stepStatus(approve), stepID); err != nil {
		return Approval{}, err
	}

	if !approve {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET status=$1, finished_at=now() WHERE id=$2`, s.tables.approvals), StatusRejected, approvalID); err != nil {
			return Approval{}, err
		}
		a.Status = StatusRejected
		return a, s.finish(ctx, tx, a, actor, action, comment)
	}

	stepDone := mode == string(ModeAny)
	if mode == string(ModeAll) {
		stepDone = actedCount+1 >= len(approvers)
	}
	if !stepDone {
		return a, tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET status=2 WHERE approval_id=$1 AND step_no=$2`, s.tables.steps), approvalID, a.CurrentStep); err != nil {
		return Approval{}, err
	}
	var nextStep int16
	err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT step_no FROM %s WHERE approval_id=$1 AND step_no>$2 ORDER BY step_no LIMIT 1`, s.tables.steps),
		approvalID, a.CurrentStep).Scan(&nextStep)
	if errors.Is(err, pgx.ErrNoRows) {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET status=$1, finished_at=now() WHERE id=$2`, s.tables.approvals), StatusApproved, approvalID); err != nil {
			return Approval{}, err
		}
		a.Status = StatusApproved
		return a, s.finish(ctx, tx, a, actor, action, comment)
	}
	if err != nil {
		return Approval{}, err
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET current_step=$1 WHERE id=$2`, s.tables.approvals), nextStep, approvalID); err != nil {
		return Approval{}, err
	}
	a.CurrentStep = nextStep
	return a, s.finish(ctx, tx, a, actor, action, comment)
}

func stepStatus(approve bool) int16 {
	if approve {
		return 2
	}
	return 3
}

func containsString(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// AddApprover adds newApprover to the current step (加签). Duplicate adds are
// idempotent. A step that already reached MaxCountersignApprovers approvers may
// not be extended by a new one — see the cap documented on Start.
func (s *Store) AddApprover(ctx context.Context, tenantID, approvalID, actor, newApprover string) error {
	return s.mutateStepApprovers(ctx, tenantID, approvalID, actor, newApprover, true)
}

// Transfer replaces actor with toActor on the current step (转交).
func (s *Store) Transfer(ctx context.Context, tenantID, approvalID, actor, toActor string) error {
	return s.mutateStepApprovers(ctx, tenantID, approvalID, actor, toActor, false)
}

func (s *Store) mutateStepApprovers(ctx context.Context, tenantID, approvalID, actor, target string, add bool) error {
	if target == "" || target == actor {
		return &Violation{Code: "ADM_APPROVAL_INVALID", HTTPStatus: 422, Detail: "invalid target approver"}
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var requestedBy string
	var status Status
	var currentStep int16
	err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT requested_by, status, current_step FROM %s WHERE id=$1 AND tenant_id=$2 FOR UPDATE`, s.tables.approvals),
		approvalID, tenantID).Scan(&requestedBy, &status, &currentStep)
	if errors.Is(err, pgx.ErrNoRows) {
		return &Violation{Code: "ADM_APPROVAL_NOT_FOUND", HTTPStatus: 404}
	}
	if err != nil {
		return err
	}
	if status != StatusPending {
		return &Violation{Code: "ADM_APPROVAL_STATE_INVALID", HTTPStatus: 409}
	}
	if requestedBy == target {
		return &Violation{Code: "ADM_APPROVAL_SELF_REVIEW", HTTPStatus: 403, Detail: "requester cannot be added as approver"}
	}
	var stepID int64
	var mode string
	var raw []byte
	err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT id, mode, approvers::text FROM %s WHERE approval_id=$1 AND step_no=$2 FOR UPDATE`, s.tables.steps),
		approvalID, currentStep).Scan(&stepID, &mode, &raw)
	if err != nil {
		return err
	}
	var approvers []string
	if err := json.Unmarshal(raw, &approvers); err != nil {
		return err
	}
	if !containsString(approvers, actor) {
		return &Violation{Code: "ADM_APPROVAL_NOT_APPROVER", HTTPStatus: 403}
	}
	if add {
		if !containsString(approvers, target) {
			if mode == string(ModeAll) && len(approvers)+1 > MaxCountersignApprovers {
				return &Violation{
					Code: "ADM_APPROVAL_FLOW_INVALID", HTTPStatus: 422,
					Detail: fmt.Sprintf("countersign (all) step supports at most %d approvers", MaxCountersignApprovers),
				}
			}
			approvers = append(approvers, target)
		}
	} else {
		replaced := make([]string, 0, len(approvers))
		for _, item := range approvers {
			if item == actor {
				replaced = append(replaced, target)
				continue
			}
			replaced = append(replaced, item)
		}
		approvers = replaced
	}
	body, err := json.Marshal(approvers)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET approvers=$1::jsonb WHERE id=$2`, s.tables.steps), string(body), stepID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// finish commits the transaction that closed (or advanced) the approval and,
// after the commit lands, routes the completion through the shared audit and
// notification sinks installed on the store.
func (s *Store) finish(ctx context.Context, tx pgx.Tx, a Approval, actor, action, comment string) error {
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.record(ctx, AuditEvent{
		TenantID: a.TenantID, ActorID: actor, Action: "approval." + action,
		ObjectType: a.ObjectType, ObjectID: a.ObjectID, Note: comment,
		Before: map[string]any{"status": StatusPending}, After: map[string]any{"status": a.Status, "current_step": a.CurrentStep},
	})
	if a.Status == StatusApproved || a.Status == StatusRejected {
		s.notify(ctx, a.TenantID, a.RequestedBy, "approval_result", "审批结果", "审批单 "+a.ID+" 状态 "+strconv.Itoa(int(a.Status)))
	}
	return nil
}
