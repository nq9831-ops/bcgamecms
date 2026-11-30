package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"bcgame/internal/admin"
	"bcgame/internal/api"
	"bcgame/internal/slot"
)

// RegisterSlotRoutes mounts the player and administrative slot API. It also
// materializes the two default rule sets for the gateway's default tenant when
// they are not present. An optional audit store enables auditing for admin routes.
// The caller owns the supplied mux and service.
func RegisterSlotRoutes(mux *http.ServeMux, server *Server, slots *slot.Service, auditStores ...*admin.Store) error {
	if mux == nil || server == nil || slots == nil {
		return errors.New("gateway: slot routes require mux, server and service")
	}
	if err := initializeSlotDefaults(context.Background(), slots, server.cfg.DefaultTenant); err != nil {
		return err
	}
	routes := &slotRoutes{server: server, slots: slots}
	if len(auditStores) > 0 {
		routes.audit = auditStores[0]
	}
	server.private(mux, http.MethodPost, "/v1/slots/spins", routes.postSpin)
	server.private(mux, http.MethodGet, "/v1/slots/spins/{id}", routes.getSpin)
	server.public(mux, http.MethodGet, "/v1/slots/configs/{game_id}", routes.getConfig)
	routes.admin(mux, http.MethodPut, "/v1/slots/configs/{game_id}", routes.putConfig)
	routes.admin(mux, http.MethodGet, "/v1/slots/math/{game_id}", routes.getMath)
	routes.admin(mux, http.MethodGet, "/v1/slots/stats/{game_id}", routes.getStats)
	return nil
}

func initializeSlotDefaults(ctx context.Context, slots *slot.Service, tenantID string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for _, gameID := range []string{slot.FruitMachineGameID, slot.MahjongGameID} {
		if _, err := slots.ActiveConfig(ctx, tenantID, gameID); err == nil {
			continue
		} else if !errors.Is(err, slot.ErrConfigNotFound) {
			return err
		}
		cfg, err := slot.DefaultConfig(gameID)
		if err != nil {
			return err
		}
		if _, err := slots.SaveConfig(ctx, tenantID, cfg); err != nil {
			return err
		}
	}
	return nil
}

type slotRoutes struct {
	server *Server
	slots  *slot.Service
	audit  *admin.Store
}

type slotSpinRequest struct {
	RoundID        string `json:"round_id"`
	GameID         string `json:"game_id"`
	TableID        string `json:"table_id"`
	Currency       string `json:"currency"`
	Stake          int64  `json:"stake"`
	IdempotencyKey string `json:"idempotency_key"`
}

func (h *slotRoutes) postSpin(w http.ResponseWriter, r *http.Request) {
	identity, ok := api.IdentityFromContext(r.Context())
	if !ok || identity.TenantID == "" || identity.UserID == "" {
		api.WriteError(w, r, http.StatusUnauthorized, api.CodeUnauthenticated, "player identity is required")
		return
	}
	var request slotSpinRequest
	if !decodeSlotJSON(w, r, &request) {
		return
	}
	if request.IdempotencyKey == "" {
		request.IdempotencyKey = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	}
	spin, err := h.slots.Spin(r.Context(), slot.SpinRequest{
		TenantID: identity.TenantID, UserID: identity.UserID, RoundID: request.RoundID,
		GameID: request.GameID, TableID: request.TableID, Currency: request.Currency,
		Stake: request.Stake, IdempotencyKey: request.IdempotencyKey,
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, spin)
}

func (h *slotRoutes) getSpin(w http.ResponseWriter, r *http.Request) {
	identity, ok := api.IdentityFromContext(r.Context())
	if !ok || identity.TenantID == "" || identity.UserID == "" {
		api.WriteError(w, r, http.StatusUnauthorized, api.CodeUnauthenticated, "player identity is required")
		return
	}
	spin, err := h.slots.GetSpin(r.Context(), identity.TenantID, r.PathValue("id"), identity.UserID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, spin)
}

func (h *slotRoutes) getConfig(w http.ResponseWriter, r *http.Request) {
	tenantID := h.publicTenant(r)
	cfg, err := h.slots.ActiveConfig(r.Context(), tenantID, r.PathValue("game_id"))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, cfg)
}

func (h *slotRoutes) putConfig(w http.ResponseWriter, r *http.Request) {
	var request struct {
		TenantID string `json:"tenant_id"`
		slot.Config
	}
	if !decodeSlotJSON(w, r, &request) {
		return
	}
	tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if request.TenantID != "" {
		request.TenantID = strings.TrimSpace(request.TenantID)
		if tenantID != "" && tenantID != request.TenantID {
			api.WriteError(w, r, http.StatusBadRequest, api.CodeBadRequest, "tenant_id does not match query")
			return
		}
		tenantID = request.TenantID
	}
	if tenantID == "" {
		tenantID = h.server.cfg.DefaultTenant
	}
	if request.GameID != r.PathValue("game_id") {
		api.WriteError(w, r, http.StatusBadRequest, api.CodeBadRequest, "game_id must match the route")
		return
	}
	cfg, err := h.slots.SaveConfig(r.Context(), tenantID, request.Config)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, cfg)
}

func (h *slotRoutes) getMath(w http.ResponseWriter, r *http.Request) {
	cfg, err := h.slots.ActiveConfig(r.Context(), h.adminTenant(r), r.PathValue("game_id"))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	report, err := slot.Analyze(cfg.Config)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, report)
}

func (h *slotRoutes) getStats(w http.ResponseWriter, r *http.Request) {
	stats, err := h.slots.Stats(r.Context(), h.adminTenant(r), r.PathValue("game_id"))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, stats)
}

func (h *slotRoutes) admin(mux *http.ServeMux, method, pattern string, handler http.HandlerFunc) {
	next := h.server.limiter.Middleware(handler)
	if h.audit != nil {
		next = admin.Audit(h.audit, next)
	}
	mux.Handle(method+" "+pattern, admin.Authenticate(h.server.cfg.AdminToken, h.server.cfg.AdminActor, next))
}

func (h *slotRoutes) publicTenant(r *http.Request) string {
	if identity, ok := api.IdentityFromContext(r.Context()); ok && identity.TenantID != "" {
		return identity.TenantID
	}
	if tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id")); tenantID != "" {
		return tenantID
	}
	return h.server.cfg.DefaultTenant
}

func (h *slotRoutes) adminTenant(r *http.Request) string {
	if tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id")); tenantID != "" {
		return tenantID
	}
	return h.server.cfg.DefaultTenant
}

func decodeSlotJSON(w http.ResponseWriter, r *http.Request, target any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		writeDecodeError(w, r, err)
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		api.WriteError(w, r, http.StatusBadRequest, api.CodeBadRequest, "body must contain one JSON object")
		return false
	}
	return true
}

func (h *slotRoutes) writeError(w http.ResponseWriter, r *http.Request, err error) {
	if writeResponsibleViolation(w, r, err) {
		return
	}
	switch {
	case errors.Is(err, slot.ErrInvalidRequest):
		api.WriteError(w, r, http.StatusBadRequest, api.CodeBadRequest, "invalid request")
	case errors.Is(err, slot.ErrResultNotReady):
		api.WriteError(w, r, http.StatusConflict, api.CodeConflict, "slot result is not ready")
	case errors.Is(err, slot.ErrSpinNotFound), errors.Is(err, slot.ErrConfigNotFound):
		api.WriteError(w, r, http.StatusNotFound, api.CodeNotFound, "slot resource not found")
	case errors.Is(err, slot.ErrConfigDisabled):
		api.WriteError(w, r, http.StatusConflict, "GAME_DISABLED", "slot game is disabled")
	default:
		h.server.respondError(w, r, "slot operation", err)
	}
}
