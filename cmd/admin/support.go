package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"

	"bcgame/internal/admin"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type supportAuthorizationHandler struct {
	pool   *pgxpool.Pool
	schema string
	next   http.Handler
}

func newSupportAuthorizationHandler(pool *pgxpool.Pool, schema string, next http.Handler) *supportAuthorizationHandler {
	return &supportAuthorizationHandler{pool: pool, schema: schema, next: next}
}

func (h *supportAuthorizationHandler) registerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/admin/tickets", h.createTicket)
	mux.Handle("GET /v1/admin/tickets", h.next)
	mux.HandleFunc("GET /v1/admin/tickets/{id}", h.getTicket)
	mux.HandleFunc("PATCH /v1/admin/tickets/{id}", h.updateTicket)
	mux.HandleFunc("POST /v1/admin/tickets/{id}/messages", h.appendMessage)
}

func (h *supportAuthorizationHandler) createTicket(w http.ResponseWriter, r *http.Request) {
	tenantID := admin.EffectiveTenantID(r)
	if tenantID == "" {
		h.next.ServeHTTP(w, r)
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAggregateJSONBytes))
	if err != nil {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid request body")
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	var body map[string]json.RawMessage
	if err := json.Unmarshal(data, &body); err != nil || body == nil {
		h.next.ServeHTTP(w, r)
		return
	}
	body["tenant_id"], _ = json.Marshal(tenantID)
	encoded, err := json.Marshal(body)
	if err != nil {
		writeAggregateError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to authorize ticket tenant")
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(encoded))
	r.ContentLength = int64(len(encoded))
	h.next.ServeHTTP(w, r)
}

func (h *supportAuthorizationHandler) getTicket(w http.ResponseWriter, r *http.Request) {
	h.guardTicketTenant(w, r)
}

func (h *supportAuthorizationHandler) updateTicket(w http.ResponseWriter, r *http.Request) {
	h.guardTicketTenant(w, r)
}

func (h *supportAuthorizationHandler) appendMessage(w http.ResponseWriter, r *http.Request) {
	h.guardTicketTenant(w, r)
}

func (h *supportAuthorizationHandler) guardTicketTenant(w http.ResponseWriter, r *http.Request) {
	tenantID := admin.EffectiveTenantID(r)
	if tenantID == "" {
		h.next.ServeHTTP(w, r)
		return
	}
	var exists bool
	err := h.pool.QueryRow(r.Context(), `SELECT EXISTS (
		SELECT 1 FROM `+pgx.Identifier{h.schema, "tickets"}.Sanitize()+`
		WHERE id=$1 AND tenant_id=$2
	)`, r.PathValue("id"), tenantID).Scan(&exists)
	if err != nil {
		writeAggregateError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to authorize ticket tenant")
		return
	}
	if !exists {
		writeAggregateError(w, r, http.StatusNotFound, "NOT_FOUND", "ticket not found")
		return
	}
	h.next.ServeHTTP(w, r)
}
