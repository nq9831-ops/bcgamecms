package main

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"bcgame/internal/api"
	"bcgame/internal/risk"
)

type riskRulesHandler struct {
	store *risk.Store
}

type createRiskRuleRequest struct {
	TenantID string `json:"tenant_id"`
	risk.RuleInput
}

func (h *riskRulesHandler) registerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/admin/risk/rules", h.createRule)
	mux.HandleFunc("GET /v1/admin/risk/rules", h.listRules)
	mux.HandleFunc("PATCH /v1/admin/risk/rules/{id}", h.updateRule)
	mux.HandleFunc("DELETE /v1/admin/risk/rules/{id}", h.deleteRule)
}

func (h *riskRulesHandler) createRule(w http.ResponseWriter, r *http.Request) {
	var request createRiskRuleRequest
	if !decodeRiskJSON(w, r, &request) {
		return
	}
	tenantID := authorizedRequestTenant(r, request.TenantID)
	if tenantID == "" {
		writeRiskError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	rule, err := h.store.CreateRule(r.Context(), tenantID, request.RuleInput)
	if err != nil {
		h.writeStoreError(w, r, err, "create rule")
		return
	}
	writeAggregateJSON(w, http.StatusCreated, rule)
}

func (h *riskRulesHandler) listRules(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := riskRequestTenant(w, r)
	if !ok {
		return
	}
	rules, err := h.store.ListRules(r.Context(), tenantID, r.URL.Query().Get("scene"))
	if err != nil {
		h.writeStoreError(w, r, err, "list rules")
		return
	}
	writeAggregateJSON(w, http.StatusOK, rules)
}

func (h *riskRulesHandler) updateRule(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := riskRequestTenant(w, r)
	if !ok {
		return
	}
	id, ok := aggregatePathID(w, r)
	if !ok {
		return
	}
	var patch risk.RulePatch
	if !decodeRiskJSON(w, r, &patch) {
		return
	}
	rule, err := h.store.UpdateRule(r.Context(), tenantID, id, patch)
	if err != nil {
		h.writeStoreError(w, r, err, "update rule")
		return
	}
	writeAggregateJSON(w, http.StatusOK, rule)
}

func (h *riskRulesHandler) deleteRule(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := riskRequestTenant(w, r)
	if !ok {
		return
	}
	id, ok := aggregatePathID(w, r)
	if !ok {
		return
	}
	if err := h.store.DeleteRule(r.Context(), tenantID, id); err != nil {
		h.writeStoreError(w, r, err, "delete rule")
		return
	}
	writeAggregateJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func riskRequestTenant(w http.ResponseWriter, r *http.Request) (string, bool) {
	tenantID := authorizedRequestTenant(r, r.URL.Query().Get("tenant_id"))
	if tenantID == "" {
		writeRiskError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return "", false
	}
	return tenantID, true
}

func decodeRiskJSON(w http.ResponseWriter, r *http.Request, dest any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxAggregateJSONBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dest); err != nil {
		writeAggregateMultipartError(w, r, err)
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		writeRiskError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid JSON body")
		return false
	}
	return true
}

func (h *riskRulesHandler) writeStoreError(w http.ResponseWriter, r *http.Request, err error, operation string) {
	switch {
	case errors.Is(err, risk.ErrRuleNotFound):
		writeRiskError(w, r, http.StatusNotFound, "RULE_NOT_FOUND", "rule not found")
	case errors.Is(err, risk.ErrInvalidRule):
		writeRiskError(w, r, http.StatusBadRequest, "INVALID_RULE", err.Error())
	default:
		slog.Error("admin risk operation failed", "request_id", api.RequestIDFromContext(r.Context()), "operation", operation, "error", err)
		writeRiskError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "risk operation failed")
	}
}

func writeRiskError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	writeAggregateError(w, r, status, code, message)
}
