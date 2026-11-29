package main

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"bcgame/internal/withdraw"
)

func (a *adminAggregate) registerPayeeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/admin/payees/verifications", a.listPayeeVerifications)
	mux.HandleFunc("POST /v1/admin/payees/{id}/review", a.reviewPayeeVerification)
}

func (a *adminAggregate) listPayeeVerifications(w http.ResponseWriter, r *http.Request) {
	tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if tenantID == "" {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 200 {
			writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "limit must be 1..200")
			return
		}
		limit = parsed
	}
	var status int16
	if raw := strings.TrimSpace(r.URL.Query().Get("status")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 || parsed > 3 {
			writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "status must be 0..3")
			return
		}
		status = int16(parsed)
	}
	items, next, err := a.withdrawals.ListPayeeVerificationsPage(r.Context(), tenantID, status, strings.TrimSpace(r.URL.Query().Get("cursor")), limit)
	if err != nil {
		if errors.Is(err, withdraw.ErrInvalidPayeeVerificationCursor) {
			writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid cursor")
			return
		}
		writeAggregateOperationError(w, r, http.StatusInternalServerError, "PAYEE_LIST_FAILED", "failed to list payee verifications")
		return
	}
	writeAggregateJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": next})
}

func (a *adminAggregate) reviewPayeeVerification(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TenantID   string `json:"tenant_id"`
		Approve    bool   `json:"approve"`
		RejectCode string `json:"reject_code"`
	}
	if !decodeAggregateJSON(w, r, &body) {
		return
	}
	if body.TenantID == "" || !body.Approve && strings.TrimSpace(body.RejectCode) == "" {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id and reject_code (when rejecting) are required")
		return
	}
	if err := a.withdrawals.ReviewPayeeVerification(r.Context(), body.TenantID, r.PathValue("id"), a.actor, body.Approve, body.RejectCode); err != nil {
		writeAggregateOperationError(w, r, http.StatusConflict, "PAYEE_REVIEW_FAILED", "payee verification review failed")
		return
	}
	writeAggregateJSON(w, http.StatusOK, map[string]string{"status": "reviewed"})
}
