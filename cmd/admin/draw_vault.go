package main

import (
	"errors"
	"net/http"
	"os"
	"strings"

	"bcgame/internal/draw"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type drawVaultHandler struct {
	store *draw.Store
	vault *draw.Vault
	actor string
	mux   *http.ServeMux
}

func newDrawVaultHandler(pool *pgxpool.Pool, schema, actor string) (*drawVaultHandler, error) {
	store, err := draw.NewStore(pool, schema)
	if err != nil {
		return nil, err
	}
	vault, err := draw.NewVault(store, draw.VaultConfig{PasswordHash: os.Getenv("DRAW_VAULT_PASSWORD")})
	if err != nil {
		return nil, err
	}
	h := &drawVaultHandler{store: store, vault: vault, actor: strings.TrimSpace(actor), mux: http.NewServeMux()}
	h.registerRoutes(h.mux)
	return h, nil
}

func (h *drawVaultHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

func (h *drawVaultHandler) registerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/admin/draws", h.listDraws)
	mux.HandleFunc("GET /v1/admin/draws/{draw_id}", h.getDraw)
	mux.HandleFunc("POST /v1/admin/draws/{draw_id}/vault-preview", h.preview)
}

func (h *drawVaultHandler) listDraws(w http.ResponseWriter, r *http.Request) {
	tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if tenantID == "" {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	limit, ok := aggregateLimit(w, r)
	if !ok {
		return
	}
	items, err := h.store.ListDraws(r.Context(), tenantID, limit)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeAggregateJSON(w, http.StatusOK, items)
}

func (h *drawVaultHandler) getDraw(w http.ResponseWriter, r *http.Request) {
	tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if tenantID == "" {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	item, err := h.store.GetDraw(r.Context(), tenantID, r.PathValue("draw_id"))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeAggregateJSON(w, http.StatusOK, item)
}

func (h *drawVaultHandler) preview(w http.ResponseWriter, r *http.Request) {
	tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	var request struct {
		Password string `json:"password"`
		Reason   string `json:"reason"`
	}
	if !decodeAggregateJSON(w, r, &request) {
		return
	}
	drawID := r.PathValue("draw_id")
	preview, err := h.vault.Preview(r.Context(), draw.VaultRequest{
		Actor: h.actor, TenantID: tenantID, DrawID: drawID, IP: r.RemoteAddr, Reason: request.Reason, Password: request.Password,
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeAggregateJSON(w, http.StatusOK, preview)
}

func (h *drawVaultHandler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeAggregateError(w, r, http.StatusNotFound, "DRAW_NOT_FOUND", "draw not found")
	case errors.Is(err, draw.ErrInvalidInput):
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid draw request")
	case errors.Is(err, draw.ErrInvalidTransition):
		writeAggregateError(w, r, http.StatusConflict, "INVALID_DRAW_STATE", "draw state transition is not allowed")
	case errors.Is(err, draw.ErrVaultPassword):
		writeAggregateError(w, r, http.StatusUnauthorized, "VAULT_AUTH_FAILED", "invalid vault password")
	case errors.Is(err, draw.ErrVaultLocked):
		writeAggregateError(w, r, http.StatusTooManyRequests, "VAULT_LOCKED", "vault is temporarily locked")
	case errors.Is(err, draw.ErrVaultNotConfigured):
		writeAggregateError(w, r, http.StatusServiceUnavailable, "VAULT_NOT_CONFIGURED", "draw vault is not configured")
	default:
		writeAggregateOperationError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "draw operation failed")
	}
}
