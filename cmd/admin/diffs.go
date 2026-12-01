package main

import (
	"errors"
	"net/http"

	"bcgame/internal/deposit"

	"github.com/jackc/pgx/v5"
)

type diffActionRequest struct {
	TenantID   string `json:"tenant_id"`
	Reason     string `json:"reason"`
	Resolution string `json:"resolution"`
}

func (a *adminAggregate) registerDiffRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/admin/diffs/{id}/request-credit", a.requestDiffCredit)
	mux.HandleFunc("POST /v1/admin/diffs/{id}/approve-credit", a.approveDiffCredit)
	mux.HandleFunc("POST /v1/admin/diffs/{id}/reject", a.rejectDiff)
	mux.HandleFunc("POST /v1/admin/diffs/{id}/close", a.closeDiff)
}

func (a *adminAggregate) loadDiffForTenant(w http.ResponseWriter, r *http.Request, tenantID string) (int64, bool) {
	id, ok := aggregatePathID(w, r)
	if !ok {
		return 0, false
	}
	var storedTenant string
	err := a.aggregatePool.QueryRow(r.Context(),
		`SELECT tenant_id FROM deposit_diffs WHERE id=$1`, id).Scan(&storedTenant)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && storedTenant != tenantID {
		writeAggregateError(w, r, http.StatusNotFound, "DIFF_NOT_FOUND", "diff not found")
		return 0, false
	}
	if err != nil {
		writeAggregateOperationError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load diff")
		return 0, false
	}
	return id, true
}

func (a *adminAggregate) requestDiffCredit(w http.ResponseWriter, r *http.Request) {
	var body diffActionRequest
	if !decodeAggregateJSON(w, r, &body) {
		return
	}
	tenantID := authorizedRequestTenant(r, body.TenantID)
	if tenantID == "" {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	id, ok := a.loadDiffForTenant(w, r, tenantID)
	if !ok {
		return
	}
	if err := a.deposits.RequestManualCredit(r.Context(), tenantID, id, a.actor, body.Reason); err != nil {
		writeAggregateOperationError(w, r, http.StatusConflict, "DIFF_REQUEST_CREDIT_FAILED", "manual credit could not be requested")
		return
	}
	writeAggregateJSON(w, http.StatusOK, map[string]string{"status": "requested"})
}

func (a *adminAggregate) approveDiffCredit(w http.ResponseWriter, r *http.Request) {
	var body diffActionRequest
	if !decodeAggregateJSON(w, r, &body) {
		return
	}
	tenantID := authorizedRequestTenant(r, body.TenantID)
	if tenantID == "" {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	id, ok := a.loadDiffForTenant(w, r, tenantID)
	if !ok {
		return
	}
	if err := a.deposits.ApproveManualCredit(r.Context(), a.ledger, tenantID, id, a.actor, body.Resolution); err != nil {
		writeAggregateOperationError(w, r, http.StatusConflict, "DIFF_APPROVE_CREDIT_FAILED", "manual credit could not be approved")
		return
	}
	writeAggregateJSON(w, http.StatusOK, map[string]string{"status": "approved"})
}

func (a *adminAggregate) rejectDiff(w http.ResponseWriter, r *http.Request) {
	var body diffActionRequest
	if !decodeAggregateJSON(w, r, &body) {
		return
	}
	tenantID := authorizedRequestTenant(r, body.TenantID)
	if tenantID == "" {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	id, ok := a.loadDiffForTenant(w, r, tenantID)
	if !ok {
		return
	}
	if err := a.deposits.RejectDiff(r.Context(), tenantID, id, a.actor, body.Reason); err != nil {
		writeAggregateOperationError(w, r, http.StatusConflict, "DIFF_REJECT_FAILED", "diff could not be rejected")
		return
	}
	writeAggregateJSON(w, http.StatusOK, map[string]string{"status": "rejected"})
}

func (a *adminAggregate) closeDiff(w http.ResponseWriter, r *http.Request) {
	var body diffActionRequest
	if !decodeAggregateJSON(w, r, &body) {
		return
	}
	tenantID := authorizedRequestTenant(r, body.TenantID)
	if tenantID == "" {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	id, ok := a.loadDiffForTenant(w, r, tenantID)
	if !ok {
		return
	}
	tx, err := a.aggregatePool.Begin(r.Context())
	if err != nil {
		writeAggregateOperationError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to close diff")
		return
	}
	defer tx.Rollback(r.Context())
	if err := a.deposits.CloseDiffInTx(r.Context(), tx, tenantID, id, deposit.DiffClosure{
		OperatorID: a.actor,
		Resolution: body.Resolution,
	}); err != nil {
		writeAggregateOperationError(w, r, http.StatusConflict, "DIFF_CLOSE_FAILED", "diff could not be closed")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeAggregateOperationError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to commit diff closure")
		return
	}
	writeAggregateJSON(w, http.StatusOK, map[string]string{"status": "closed"})
}
