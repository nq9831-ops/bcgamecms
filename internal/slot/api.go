package slot

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// Identity is supplied by the authenticated gateway. Config writes and
// aggregate/math reports require CanConfigure; spin reads are always scoped to
// the authenticated player and never provide an ordinary backend preview.
type Identity interface {
	TenantID(*http.Request) (string, error)
	UserID(*http.Request) (string, error)
	CanConfigure(*http.Request) bool
}

type Handler struct {
	service  *Service
	identity Identity
}

func NewHandler(service *Service, identity Identity) *Handler {
	return &Handler{service: service, identity: identity}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.service == nil || h.identity == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "unavailable", "slot service is not configured")
		return
	}
	path := strings.Trim(r.URL.Path, "/")
	parts := strings.Split(path, "/")
	if len(parts) < 3 || parts[0] != "v1" || parts[1] != "slots" {
		writeAPIError(w, http.StatusNotFound, "not_found", "route not found")
		return
	}
	tenantID, err := h.identity.TenantID(r)
	if err != nil || tenantID == "" {
		writeAPIError(w, http.StatusUnauthorized, "unauthorized", "tenant identity is required")
		return
	}
	switch {
	case len(parts) == 3 && parts[2] == "spins" && r.Method == http.MethodPost:
		h.postSpin(w, r, tenantID)
	case len(parts) == 4 && parts[2] == "spins" && r.Method == http.MethodGet:
		h.getSpin(w, r, tenantID, parts[3])
	case len(parts) == 4 && parts[2] == "configs" && r.Method == http.MethodGet:
		h.getConfig(w, r, tenantID, parts[3])
	case len(parts) == 4 && parts[2] == "configs" && r.Method == http.MethodPut:
		h.putConfig(w, r, tenantID, parts[3])
	case len(parts) == 4 && parts[2] == "math" && r.Method == http.MethodGet:
		h.getMath(w, r, tenantID, parts[3])
	case len(parts) == 4 && parts[2] == "stats" && r.Method == http.MethodGet:
		h.getStats(w, r, tenantID, parts[3])
	default:
		writeAPIError(w, http.StatusNotFound, "not_found", "route not found")
	}
}

type spinHTTPRequest struct {
	RoundID        string `json:"round_id"`
	GameID         string `json:"game_id"`
	TableID        string `json:"table_id"`
	Currency       string `json:"currency"`
	Stake          int64  `json:"stake"`
	IdempotencyKey string `json:"idempotency_key"`
}

func (h *Handler) postSpin(w http.ResponseWriter, r *http.Request, tenantID string) {
	userID, err := h.identity.UserID(r)
	if err != nil || userID == "" {
		writeAPIError(w, http.StatusUnauthorized, "unauthorized", "user identity is required")
		return
	}
	var req spinHTTPRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	spin, err := h.service.Spin(r.Context(), SpinRequest{
		TenantID: tenantID, UserID: userID, RoundID: req.RoundID, GameID: req.GameID,
		TableID: req.TableID, Currency: req.Currency, Stake: req.Stake, IdempotencyKey: req.IdempotencyKey,
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, spin)
}

func (h *Handler) getSpin(w http.ResponseWriter, r *http.Request, tenantID, spinID string) {
	userID, err := h.identity.UserID(r)
	if err != nil || userID == "" {
		writeAPIError(w, http.StatusUnauthorized, "unauthorized", "user identity is required")
		return
	}
	spin, err := h.service.GetSpin(r.Context(), tenantID, spinID, userID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, spin)
}

func (h *Handler) getConfig(w http.ResponseWriter, r *http.Request, tenantID, gameID string) {
	cfg, err := h.service.ActiveConfig(r.Context(), tenantID, gameID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

func (h *Handler) putConfig(w http.ResponseWriter, r *http.Request, tenantID, gameID string) {
	if !h.identity.CanConfigure(r) {
		writeAPIError(w, http.StatusForbidden, "forbidden", "slot configuration permission is required")
		return
	}
	var cfg Config
	if err := decodeJSON(w, r, &cfg); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if cfg.GameID != gameID {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "game_id must match the route")
		return
	}
	saved, err := h.service.SaveConfig(r.Context(), tenantID, cfg)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (h *Handler) getMath(w http.ResponseWriter, r *http.Request, tenantID, gameID string) {
	if !h.identity.CanConfigure(r) {
		writeAPIError(w, http.StatusForbidden, "forbidden", "slot configuration permission is required")
		return
	}
	vc, err := h.service.ActiveConfig(r.Context(), tenantID, gameID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	report, err := Analyze(vc.Config)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func (h *Handler) getStats(w http.ResponseWriter, r *http.Request, tenantID, gameID string) {
	if !h.identity.CanConfigure(r) {
		writeAPIError(w, http.StatusForbidden, "forbidden", "slot configuration permission is required")
		return
	}
	stats, err := h.service.Stats(r.Context(), tenantID, gameID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, target any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("request body must contain one JSON object")
	}
	return nil
}

func writeServiceError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrResultNotReady):
		writeAPIError(w, http.StatusConflict, "result_not_ready", err.Error())
	case errors.Is(err, ErrSpinNotFound), errors.Is(err, ErrConfigNotFound):
		writeAPIError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, ErrConfigDisabled):
		writeAPIError(w, http.StatusConflict, "game_disabled", err.Error())
	default:
		writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
	}
}

func writeAPIError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
