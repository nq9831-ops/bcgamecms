package approval

import (
	"context"
	"fmt"
)

// Get returns one approval by id scoped to a tenant. It is a read-only lookup
// used by composition-layer adapters (e.g. CS dispute refunds) that need to
// re-check an approval's status after opening it. A missing or cross-tenant
// record yields pgx.ErrNoRows so callers can apply their own fail-closed policy.
func (s *Store) Get(ctx context.Context, tenantID, approvalID string) (Approval, error) {
	var a Approval
	err := s.pool.QueryRow(ctx, fmt.Sprintf(`SELECT id, tenant_id, flow_code, flow_version, object_type, object_id,
		status, current_step, requested_by, created_at FROM %s WHERE id=$1 AND tenant_id=$2`,
		s.tables.approvals), approvalID, tenantID).
		Scan(&a.ID, &a.TenantID, &a.FlowCode, &a.FlowVersion, &a.ObjectType, &a.ObjectID,
			&a.Status, &a.CurrentStep, &a.RequestedBy, &a.CreatedAt)
	if err != nil {
		return Approval{}, err
	}
	return a, nil
}

// GetByID returns one approval by its globally-unique ULID, without a tenant
// filter. It serves composition adapters whose lookup contract carries only an
// approval id (e.g. CS dispute Status checks); callers that hold a tenant should
// prefer Get so the tenant boundary is enforced in SQL.
func (s *Store) GetByID(ctx context.Context, approvalID string) (Approval, error) {
	var a Approval
	err := s.pool.QueryRow(ctx, fmt.Sprintf(`SELECT id, tenant_id, flow_code, flow_version, object_type, object_id,
		status, current_step, requested_by, created_at FROM %s WHERE id=$1`,
		s.tables.approvals), approvalID).
		Scan(&a.ID, &a.TenantID, &a.FlowCode, &a.FlowVersion, &a.ObjectType, &a.ObjectID,
			&a.Status, &a.CurrentStep, &a.RequestedBy, &a.CreatedAt)
	if err != nil {
		return Approval{}, err
	}
	return a, nil
}

// GetByObject returns the newest approval for a tenant/object/flow triple,
// regardless of status. Useful for idempotent callers that lost the approval
// id but still hold the business object id. Returns pgx.ErrNoRows if absent.
func (s *Store) GetByObject(ctx context.Context, tenantID, flowCode, objectID string) (Approval, error) {
	var a Approval
	err := s.pool.QueryRow(ctx, fmt.Sprintf(`SELECT id, tenant_id, flow_code, flow_version, object_type, object_id,
		status, current_step, requested_by, created_at FROM %s
		WHERE tenant_id=$1 AND flow_code=$2 AND object_id=$3 ORDER BY created_at DESC LIMIT 1`,
		s.tables.approvals), tenantID, flowCode, objectID).
		Scan(&a.ID, &a.TenantID, &a.FlowCode, &a.FlowVersion, &a.ObjectType, &a.ObjectID,
			&a.Status, &a.CurrentStep, &a.RequestedBy, &a.CreatedAt)
	if err != nil {
		return Approval{}, err
	}
	return a, nil
}
