package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"bcgame/internal/risk"

	"github.com/jackc/pgx/v5/pgxpool"
)

func newRiskPool(pool *pgxpool.Pool, schema string) (*pgxpool.Pool, error) {
	config := pool.Config().Copy()
	config.ConnConfig.RuntimeParams["search_path"] = schema
	riskPool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil, fmt.Errorf("admin: create risk pool: %w", err)
	}
	return riskPool, nil
}

type riskRuleRequest struct {
	TenantID string `json:"tenant_id"`
	risk.RuleInput
}

func registerRiskRoutes(mux *http.ServeMux, store *risk.Store) {
	mux.HandleFunc("GET /v1/admin/risk/rules", func(w http.ResponseWriter, r *http.Request) {
		listRiskRules(w, r, store)
	})
	mux.HandleFunc("POST /v1/admin/risk/rules", func(w http.ResponseWriter, r *http.Request) {
		createRiskRule(w, r, store)
	})
	mux.HandleFunc("PATCH /v1/admin/risk/rules/{id}", func(w http.ResponseWriter, r *http.Request) {
		updateRiskRule(w, r, store)
	})
	mux.HandleFunc("PATCH /v1/admin/risk/rules/{id}/enabled", func(w http.ResponseWriter, r *http.Request) {
		toggleRiskRule(w, r, store)
	})
	mux.HandleFunc("DELETE /v1/admin/risk/rules/{id}", func(w http.ResponseWriter, r *http.Request) {
		softDeleteRiskRule(w, r, store)
	})
}

func listRiskRules(w http.ResponseWriter, r *http.Request, store *risk.Store) {
	tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if tenantID == "" {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	rules, err := store.ListRules(r.Context(), tenantID, strings.TrimSpace(r.URL.Query().Get("scene")))
	if err != nil {
		writeRiskError(w, r, err)
		return
	}
	writeAggregateJSON(w, http.StatusOK, rules)
}

func createRiskRule(w http.ResponseWriter, r *http.Request, store *risk.Store) {
	var body riskRuleRequest
	if !decodeAggregateJSON(w, r, &body) {
		return
	}
	rule, err := store.CreateRule(r.Context(), strings.TrimSpace(body.TenantID), body.RuleInput)
	if err != nil {
		writeRiskError(w, r, err)
		return
	}
	writeAggregateJSON(w, http.StatusCreated, rule)
}

func updateRiskRule(w http.ResponseWriter, r *http.Request, store *risk.Store) {
	id, ok := aggregatePathID(w, r)
	if !ok {
		return
	}
	var body riskRuleRequest
	if !decodeAggregateJSON(w, r, &body) {
		return
	}
	rule, err := store.UpdateRule(r.Context(), strings.TrimSpace(body.TenantID), id, body.RuleInput)
	if err != nil {
		writeRiskError(w, r, err)
		return
	}
	writeAggregateJSON(w, http.StatusOK, rule)
}

func toggleRiskRule(w http.ResponseWriter, r *http.Request, store *risk.Store) {
	id, ok := aggregatePathID(w, r)
	if !ok {
		return
	}
	var body struct {
		TenantID string `json:"tenant_id"`
		Enabled  *bool  `json:"enabled"`
	}
	if !decodeAggregateJSON(w, r, &body) || body.Enabled == nil {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id and enabled are required")
		return
	}
	if err := store.SetRuleEnabled(r.Context(), strings.TrimSpace(body.TenantID), id, *body.Enabled); err != nil {
		writeRiskError(w, r, err)
		return
	}
	writeAggregateJSON(w, http.StatusOK, map[string]any{"id": id, "enabled": *body.Enabled})
}

func softDeleteRiskRule(w http.ResponseWriter, r *http.Request, store *risk.Store) {
	id, ok := aggregatePathID(w, r)
	if !ok {
		return
	}
	if err := store.SetRuleEnabled(r.Context(), strings.TrimSpace(r.URL.Query().Get("tenant_id")), id, false); err != nil {
		writeRiskError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func writeRiskError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, risk.ErrRuleNotFound):
		writeAggregateError(w, r, http.StatusNotFound, "RISK_RULE_NOT_FOUND", "risk rule not found")
	case errors.Is(err, risk.ErrRuleConflict):
		writeAggregateError(w, r, http.StatusConflict, "RISK_RULE_CONFLICT", "risk rule code already exists")
	case errors.Is(err, risk.ErrInvalidRule):
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid risk rule")
	default:
		writeAggregateOperationError(w, r, http.StatusInternalServerError, "RISK_RULE_FAILED", "risk rule operation failed")
	}
}
