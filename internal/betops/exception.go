package betops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// RaiseException inserts an exception into the queue (BOB-010~012). Duplicate
// exceptions of the same (tenant, type, bet/round, open status) are merged by
// bumping severity and payload rather than inserting a second row.
func (s *Store) RaiseException(ctx context.Context, tenantID string, e Exception) (Exception, error) {
	if tenantID == "" || e.Type == "" {
		return Exception{}, &Violation{Code: "BOB_EXCEPTION_INVALID", HTTPStatus: 422, Detail: "type is required"}
	}
	if e.Severity < 1 || e.Severity > 4 {
		return Exception{}, &Violation{Code: "BOB_EXCEPTION_INVALID", HTTPStatus: 422, Detail: "severity must be 1..4"}
	}
	if len(e.Payload) == 0 {
		e.Payload = json.RawMessage(`{}`)
	}
	if e.ID == "" {
		return Exception{}, &Violation{Code: "BOB_EXCEPTION_INVALID", HTTPStatus: 422, Detail: "id is required"}
	}
	e.TenantID = tenantID
	if e.Status == 0 {
		e.Status = ExceptionOpen
	}

	// merge duplicate: same tenant/type and same bet or round, still open.
	var existing string
	args := []any{tenantID, e.Type, ExceptionClosed}
	mergeQuery := `SELECT id FROM bet_exceptions WHERE tenant_id=$1 AND type=$2 AND status<>$3`
	if e.BetID != nil {
		args = append(args, *e.BetID)
		mergeQuery += ` AND bet_id=$4`
	} else if e.RoundID != nil {
		args = append(args, *e.RoundID)
		mergeQuery += ` AND round_id=$4`
	} else {
		mergeQuery += ` AND bet_id IS NULL AND round_id IS NULL`
	}
	mergeQuery += ` ORDER BY created_at DESC LIMIT 1`

	var merged bool
	err := s.pool.QueryRow(ctx, mergeQuery, args...).Scan(&existing)
	if err == nil {
		merged = true
		if _, err := s.pool.Exec(ctx, `UPDATE bet_exceptions
			SET severity=GREATEST(severity,$1), payload=$2::jsonb WHERE id=$3 AND tenant_id=$4`,
			e.Severity, string(e.Payload), existing, tenantID); err != nil {
			return Exception{}, fmt.Errorf("betops: merge exception: %w", err)
		}
		e.ID = existing
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return Exception{}, fmt.Errorf("betops: find duplicate exception: %w", err)
	}

	if !merged {
		if _, err := s.pool.Exec(ctx, `INSERT INTO bet_exceptions
			(id,tenant_id,bet_id,round_id,type,severity,payload,status)
			VALUES ($1,$2,$3,$4,$5,$6,$7::jsonb,$8)`,
			e.ID, e.TenantID, e.BetID, e.RoundID, e.Type, e.Severity, string(e.Payload), e.Status); err != nil {
			return Exception{}, fmt.Errorf("betops: raise exception: %w", err)
		}
	}
	return s.GetException(ctx, tenantID, e.ID)
}

// GetException returns one tenant-scoped exception.
func (s *Store) GetException(ctx context.Context, tenantID, id string) (Exception, error) {
	var e Exception
	err := s.pool.QueryRow(ctx, `SELECT id,tenant_id,bet_id,round_id,type,severity,payload::text,
		status,owner_id,conclusion,created_at,closed_at FROM bet_exceptions WHERE id=$1 AND tenant_id=$2`, id, tenantID).
		Scan(&e.ID, &e.TenantID, &e.BetID, &e.RoundID, &e.Type, &e.Severity, &e.Payload,
			&e.Status, &e.OwnerID, &e.Conclusion, &e.CreatedAt, &e.ClosedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Exception{}, &Violation{Code: "BOB_EXCEPTION_NOT_FOUND", HTTPStatus: 404}
	}
	if err != nil {
		return Exception{}, fmt.Errorf("betops: get exception: %w", err)
	}
	return e, nil
}

// ClaimException assigns an open exception to owner with compare-and-set on
// owner_id IS NULL, so two concurrent claims cannot both win (BOB-013).
func (s *Store) ClaimException(ctx context.Context, tenantID, id, owner string) (Exception, error) {
	if owner == "" {
		return Exception{}, &Violation{Code: "BOB_EXCEPTION_INVALID_OWNER", HTTPStatus: 422, Detail: "owner is required"}
	}
	tag, err := s.pool.Exec(ctx, `UPDATE bet_exceptions SET owner_id=$1, status=$2
		WHERE id=$3 AND tenant_id=$4 AND status=$5 AND owner_id IS NULL`,
		owner, ExceptionInProgress, id, tenantID, ExceptionOpen)
	if err != nil {
		return Exception{}, fmt.Errorf("betops: claim exception: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return Exception{}, &Violation{Code: "BOB_EXCEPTION_CLAIM_CONFLICT", HTTPStatus: 409,
			Detail: "exception is not open or already claimed"}
	}
	return s.GetException(ctx, tenantID, id)
}

// ReleaseExpired returns in-progress exceptions whose owner has gone stale
// past SLA hours to the open queue (BOB-013/014). Called by the scheduler.
func (s *Store) ReleaseExpired(ctx context.Context, tenantID string) (int64, error) {
	cutoff := fmt.Sprintf("now() - interval '%d hours'", s.cfg.ExceptionSLAHours)
	query := `UPDATE bet_exceptions SET status=$1, owner_id=NULL
		WHERE status=$2 AND created_at < ` + cutoff
	args := []any{ExceptionOpen, ExceptionInProgress}
	if tenantID != "" {
		query += ` AND tenant_id=$3`
		args = append(args, tenantID)
	}
	tag, err := s.pool.Exec(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("betops: release expired: %w", err)
	}
	return tag.RowsAffected(), nil
}

// EscalationCandidates lists exceptions breaching SLA and still unresolved,
// for the alerting job (BOB-014).
func (s *Store) EscalationCandidates(ctx context.Context, tenantID string) ([]Exception, error) {
	cutoff := fmt.Sprintf("now() - interval '%d hours'", s.cfg.ExceptionSLAHours)
	query := `SELECT id,tenant_id,bet_id,round_id,type,severity,payload::text,status,
		owner_id,conclusion,created_at,closed_at FROM bet_exceptions
		WHERE status<>$1 AND created_at < ` + cutoff
	args := []any{ExceptionClosed}
	if tenantID != "" {
		query += ` AND tenant_id=$2`
		args = append(args, tenantID)
	}
	query += ` ORDER BY severity DESC, created_at ASC`
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("betops: escalation candidates: %w", err)
	}
	defer rows.Close()
	var out []Exception
	for rows.Next() {
		var e Exception
		if err := rows.Scan(&e.ID, &e.TenantID, &e.BetID, &e.RoundID, &e.Type, &e.Severity, &e.Payload,
			&e.Status, &e.OwnerID, &e.Conclusion, &e.CreatedAt, &e.ClosedAt); err != nil {
			return nil, fmt.Errorf("betops: scan escalation candidate: %w", err)
		}
		out = append(out, e)
	}
	if out == nil {
		out = []Exception{}
	}
	return out, rows.Err()
}

// ResolveException records a mandatory conclusion and closes the exception
// (BOB-015). conclusion ∈ {supplement, cancel, maintain, dispute}. An empty
// conclusion is rejected so nothing can be closed without a decision.
func (s *Store) ResolveException(ctx context.Context, tenantID, id, conclusion string) (Exception, error) {
	switch conclusion {
	case "supplement", "cancel", "maintain", "dispute":
	default:
		return Exception{}, &Violation{Code: "BOB_EXCEPTION_CONCLUSION_REQUIRED", HTTPStatus: 422,
			Detail: "conclusion must be one of supplement/cancel/maintain/dispute"}
	}
	tag, err := s.pool.Exec(ctx, `UPDATE bet_exceptions SET conclusion=$1, status=$2, closed_at=now()
		WHERE id=$3 AND tenant_id=$4 AND status<>$5`, conclusion, ExceptionClosed, id, tenantID, ExceptionClosed)
	if err != nil {
		return Exception{}, fmt.Errorf("betops: resolve exception: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return Exception{}, &Violation{Code: "BOB_EXCEPTION_NOT_RESOLVABLE", HTTPStatus: 409,
			Detail: "exception missing or already closed"}
	}
	return s.GetException(ctx, tenantID, id)
}

// BatchResolve resolves a batch of exceptions atomically: if any id is
// invalid or already closed, the whole batch rolls back (BOB-015).
func (s *Store) BatchResolve(ctx context.Context, tenantID, conclusion string, ids []string) ([]Exception, error) {
	if len(ids) == 0 {
		return nil, &Violation{Code: "BOB_EXCEPTION_EMPTY_BATCH", HTTPStatus: 422, Detail: "no ids"}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var idsUpdated []string
	for _, id := range ids {
		tag, err := tx.Exec(ctx, `UPDATE bet_exceptions SET conclusion=$1, status=$2, closed_at=now()
			WHERE id=$3 AND tenant_id=$4 AND status<>$5`, conclusion, ExceptionClosed, id, tenantID, ExceptionClosed)
		if err != nil {
			return nil, fmt.Errorf("betops: batch resolve: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return nil, &Violation{Code: "BOB_EXCEPTION_BATCH_CONFLICT", HTTPStatus: 409,
				Detail: "exception " + id + " is missing or already closed"}
		}
		idsUpdated = append(idsUpdated, id)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	result := make([]Exception, 0, len(idsUpdated))
	for _, id := range idsUpdated {
		e, err := s.GetException(ctx, tenantID, id)
		if err != nil {
			return nil, err
		}
		result = append(result, e)
	}
	return result, nil
}

// ListExceptions returns a tenant-scoped exception queue ordered by severity
// then age (BOB-012). status=0 means any.
func (s *Store) ListExceptions(ctx context.Context, tenantID string, status ExceptionStatus, limit int) ([]Exception, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	query := `SELECT id,tenant_id,bet_id,round_id,type,severity,payload::text,status,
		owner_id,conclusion,created_at,closed_at FROM bet_exceptions WHERE tenant_id=$1`
	args := []any{tenantID}
	if status != 0 {
		query += ` AND status=$2`
		args = append(args, status)
	}
	query += ` ORDER BY severity DESC, created_at ASC LIMIT $` + strconv.Itoa(len(args)+1)
	args = append(args, limit)
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("betops: list exceptions: %w", err)
	}
	defer rows.Close()
	var out []Exception
	for rows.Next() {
		var e Exception
		if err := rows.Scan(&e.ID, &e.TenantID, &e.BetID, &e.RoundID, &e.Type, &e.Severity, &e.Payload,
			&e.Status, &e.OwnerID, &e.Conclusion, &e.CreatedAt, &e.ClosedAt); err != nil {
			return nil, fmt.Errorf("betops: scan exception: %w", err)
		}
		out = append(out, e)
	}
	if out == nil {
		out = []Exception{}
	}
	return out, rows.Err()
}
