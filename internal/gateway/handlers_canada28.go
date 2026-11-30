package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"bcgame/internal/api"
	"bcgame/internal/canada28"
	"bcgame/internal/draw"

	"github.com/jackc/pgx/v5"
)

// RegisterCanada28Routes mounts the opt-in Canada28 API. It is intentionally
// independent of gateway.NewServer so deployments can enable the game without
// changing the core gateway assembly. Identity comes from the authenticated
// request context; admin mutations additionally require canAdmin.
func RegisterCanada28Routes(mux *http.ServeMux, service *canada28.Service, canAdmin func(*http.Request) bool, middleware ...func(http.Handler) http.Handler) {
	if mux == nil {
		panic("gateway: nil Canada28 mux")
	}
	if canAdmin == nil {
		canAdmin = func(*http.Request) bool { return false }
	}
	wrap := func(index int, handler http.HandlerFunc) http.Handler {
		if index < len(middleware) && middleware[index] != nil {
			return middleware[index](handler)
		}
		return handler
	}
	h := &canada28Handler{service: service, canAdmin: canAdmin}
	mux.Handle("GET /v1/games/canada28/periods/current", wrap(0, h.current))
	mux.Handle("GET /v1/games/canada28/periods/{id}", wrap(0, h.getPeriod))
	mux.Handle("POST /v1/games/canada28/bets", wrap(0, h.placeBet))
	mux.Handle("GET /v1/games/canada28/bets/{id}", wrap(0, h.getBet))
	mux.Handle("GET /v1/admin/canada28/odds", wrap(1, h.activeOdds))
	mux.Handle("PUT /v1/admin/canada28/odds", wrap(1, h.saveOdds))
	mux.Handle("POST /v1/admin/canada28/periods", wrap(1, h.createPeriod))
	mux.Handle("POST /v1/admin/canada28/periods/{id}/close", wrap(1, h.close))
	mux.Handle("POST /v1/admin/canada28/periods/{id}/reveal", wrap(1, h.reveal))
	mux.Handle("POST /v1/admin/canada28/periods/{id}/settle", wrap(1, h.settle))
	mux.Handle("POST /v1/admin/canada28/periods/{id}/void", wrap(1, h.void))
}

// RegisterCanada28VaultPreview mounts the independently password-gated peek at a
// period's sealed result. It stays separate from RegisterCanada28Routes so a
// deployment without a vault cannot expose a route that reads sealed results,
// and so operators never have to reveal a period early to check it.
func RegisterCanada28VaultPreview(mux *http.ServeMux, draws *draw.Store, vault *draw.Vault, middleware ...func(http.Handler) http.Handler) error {
	if mux == nil {
		return errors.New("gateway: nil mux for Canada28 vault preview")
	}
	if draws == nil || vault == nil {
		return errors.New("gateway: Canada28 vault preview requires the draw store and vault")
	}
	h := &canada28VaultHandler{draws: draws, vault: vault}
	var handler http.Handler = http.HandlerFunc(h.preview)
	if len(middleware) > 0 && middleware[0] != nil {
		handler = middleware[0](handler)
	}
	mux.Handle("POST /v1/admin/canada28/periods/{id}/vault-preview", handler)
	return nil
}

type canada28VaultHandler struct {
	draws *draw.Store
	vault *draw.Vault
}

// preview reads the identity installed by the admin middleware only, so neither
// the tenant nor the auditing actor can be forged by the caller.
func (h *canada28VaultHandler) preview(w http.ResponseWriter, r *http.Request) {
	identity, ok := canada28Identity(r)
	if !ok {
		api.WriteError(w, r, http.StatusUnauthorized, api.CodeUnauthenticated, "authentication is required")
		return
	}
	var payload struct {
		Password string `json:"password"`
		Reason   string `json:"reason"`
	}
	if !decodeCanada28JSON(w, r, &payload) {
		return
	}
	periodID := r.PathValue("id")
	sealed, err := h.draws.GetDraw(r.Context(), identity.TenantID, periodID)
	if errors.Is(err, pgx.ErrNoRows) {
		api.WriteError(w, r, http.StatusNotFound, api.CodeNotFound, "period not found")
		return
	}
	if err != nil {
		api.WriteError(w, r, http.StatusInternalServerError, api.CodeInternal, "vault preview failed")
		return
	}
	if sealed.GameID != canada28.GameID {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "period is not Canada28")
		return
	}
	preview, err := h.vault.Preview(r.Context(), draw.VaultRequest{
		Actor: identity.UserID, TenantID: identity.TenantID, DrawID: periodID,
		IP: r.RemoteAddr, Reason: payload.Reason, Password: payload.Password,
	})
	if err != nil {
		writeCanada28VaultError(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, preview)
}

func writeCanada28VaultError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, draw.ErrVaultPassword):
		api.WriteError(w, r, http.StatusUnauthorized, "VAULT_AUTH_FAILED", "invalid vault password")
	case errors.Is(err, draw.ErrVaultLocked):
		api.WriteError(w, r, http.StatusTooManyRequests, "VAULT_LOCKED", "vault is temporarily locked")
	case errors.Is(err, draw.ErrVaultNotConfigured):
		api.WriteError(w, r, http.StatusServiceUnavailable, "VAULT_NOT_CONFIGURED", "draw vault is not configured")
	case errors.Is(err, draw.ErrInvalidInput):
		api.WriteError(w, r, http.StatusBadRequest, api.CodeBadRequest, "reason is required for a vault preview")
	case errors.Is(err, draw.ErrCommitmentMismatch):
		api.WriteError(w, r, http.StatusConflict, "COMMITMENT_MISMATCH", "sealed result does not match the commitment")
	case errors.Is(err, pgx.ErrNoRows):
		api.WriteError(w, r, http.StatusNotFound, api.CodeNotFound, "period not found")
	default:
		api.WriteError(w, r, http.StatusInternalServerError, api.CodeInternal, "vault preview failed")
	}
}

type canada28Handler struct {
	service  *canada28.Service
	canAdmin func(*http.Request) bool
}

func canada28Identity(r *http.Request) (api.Identity, bool) {
	identity, ok := api.IdentityFromContext(r.Context())
	return identity, ok && identity.TenantID != "" && identity.UserID != ""
}

func (h *canada28Handler) available(w http.ResponseWriter, r *http.Request) bool {
	if h.service == nil {
		api.WriteError(w, r, http.StatusServiceUnavailable, "UNAVAILABLE", "canada28 service is not configured")
		return false
	}
	return true
}

func (h *canada28Handler) admin(w http.ResponseWriter, r *http.Request) (api.Identity, bool) {
	identity, ok := canada28Identity(r)
	if !ok {
		api.WriteError(w, r, http.StatusUnauthorized, api.CodeUnauthenticated, "authentication is required")
		return identity, false
	}
	if !h.canAdmin(r) {
		api.WriteError(w, r, http.StatusForbidden, api.CodeForbidden, "canada28 administration permission is required")
		return identity, false
	}
	return identity, true
}

func (h *canada28Handler) current(w http.ResponseWriter, r *http.Request) {
	identity, ok := canada28Identity(r)
	if !ok || !h.available(w, r) {
		if !ok {
			api.WriteError(w, r, http.StatusUnauthorized, api.CodeUnauthenticated, "authentication is required")
		}
		return
	}
	periods, err := h.service.ListPeriods(r.Context(), identity.TenantID, 20)
	if err != nil {
		writeCanada28Error(w, r, err)
		return
	}
	if len(periods) == 0 {
		writeCanada28Error(w, r, canada28.ErrPeriodNotFound)
		return
	}
	api.WriteData(w, r, http.StatusOK, periods[0])
}

func (h *canada28Handler) getPeriod(w http.ResponseWriter, r *http.Request) {
	identity, ok := canada28Identity(r)
	if !ok || !h.available(w, r) {
		if !ok {
			api.WriteError(w, r, http.StatusUnauthorized, api.CodeUnauthenticated, "authentication is required")
		}
		return
	}
	period, err := h.service.GetPeriod(r.Context(), identity.TenantID, r.PathValue("id"))
	if err != nil {
		writeCanada28Error(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, period)
}

func (h *canada28Handler) placeBet(w http.ResponseWriter, r *http.Request) {
	identity, ok := canada28Identity(r)
	if !ok {
		api.WriteError(w, r, http.StatusUnauthorized, api.CodeUnauthenticated, "authentication is required")
		return
	}
	var input canada28.PlaceBetInput
	if !decodeCanada28JSON(w, r, &input) {
		return
	}
	if !h.available(w, r) {
		return
	}
	input.TenantID = identity.TenantID
	input.UserID = identity.UserID
	bet, err := h.service.PlaceBet(r.Context(), input)
	if err != nil {
		writeCanada28Error(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, bet)
}

func (h *canada28Handler) getBet(w http.ResponseWriter, r *http.Request) {
	identity, ok := canada28Identity(r)
	if !ok || !h.available(w, r) {
		if !ok {
			api.WriteError(w, r, http.StatusUnauthorized, api.CodeUnauthenticated, "authentication is required")
		}
		return
	}
	bet, err := h.service.GetBet(r.Context(), identity.TenantID, r.PathValue("id"), identity.UserID)
	if err != nil {
		writeCanada28Error(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, bet)
}

func (h *canada28Handler) activeOdds(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.admin(w, r)
	if !ok || !h.available(w, r) {
		return
	}
	odds, err := h.service.ActiveOdds(r.Context(), identity.TenantID)
	if err != nil {
		writeCanada28Error(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, odds)
}

func (h *canada28Handler) saveOdds(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.admin(w, r)
	if !ok || !h.available(w, r) {
		return
	}
	var odds canada28.Odds
	if !decodeCanada28JSON(w, r, &odds) {
		return
	}
	saved, err := h.service.SaveOdds(r.Context(), identity.TenantID, odds, identity.UserID)
	if err != nil {
		writeCanada28Error(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, saved)
}

func (h *canada28Handler) createPeriod(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.admin(w, r)
	if !ok || !h.available(w, r) {
		return
	}
	var input canada28.CreatePeriodInput
	if !decodeCanada28JSON(w, r, &input) {
		return
	}
	input.TenantID = identity.TenantID
	period, err := h.service.CreatePeriod(r.Context(), input, identity.UserID)
	if err != nil {
		writeCanada28Error(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, period)
}

func (h *canada28Handler) close(w http.ResponseWriter, r *http.Request) {
	h.adminAction(w, r, func(ctx context.Context, tenantID, actor, id string) (any, error) {
		return h.service.CloseBetting(ctx, tenantID, id, actor)
	})
}

func (h *canada28Handler) reveal(w http.ResponseWriter, r *http.Request) {
	h.adminAction(w, r, func(ctx context.Context, tenantID, actor, id string) (any, error) {
		if _, err := h.service.Reveal(ctx, tenantID, id, actor); err != nil {
			return nil, err
		}
		// Return the same safe projection as players; seeds/nonce stay in the
		// trusted Service API and W43 vault, never the ordinary admin response.
		return h.service.GetPeriod(ctx, tenantID, id)
	})
}

func (h *canada28Handler) settle(w http.ResponseWriter, r *http.Request) {
	h.adminAction(w, r, func(ctx context.Context, tenantID, actor, id string) (any, error) {
		return h.service.Settle(ctx, tenantID, id, actor)
	})
}

func (h *canada28Handler) void(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.admin(w, r)
	if !ok || !h.available(w, r) {
		return
	}
	var input struct {
		Reason string `json:"reason"`
	}
	if !decodeCanada28JSON(w, r, &input) {
		return
	}
	period, err := h.service.Void(r.Context(), identity.TenantID, r.PathValue("id"), input.Reason, identity.UserID)
	if err != nil {
		writeCanada28Error(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, period)
}

func (h *canada28Handler) adminAction(w http.ResponseWriter, r *http.Request, action func(context.Context, string, string, string) (any, error)) {
	identity, ok := h.admin(w, r)
	if !ok || !h.available(w, r) {
		return
	}
	result, err := action(r.Context(), identity.TenantID, identity.UserID, r.PathValue("id"))
	if err != nil {
		writeCanada28Error(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, result)
}

func decodeCanada28JSON(w http.ResponseWriter, r *http.Request, target any) bool {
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

func writeCanada28Error(w http.ResponseWriter, r *http.Request, err error) {
	// Responsible-gambling rejections carry their own status, code and neutral
	// message; the 400 fallback below would mislabel them as validation errors.
	if writeResponsibleViolation(w, r, err) {
		return
	}
	switch {
	case errors.Is(err, canada28.ErrPeriodNotFound), errors.Is(err, canada28.ErrBetNotFound), errors.Is(err, canada28.ErrOddsNotFound):
		api.WriteError(w, r, http.StatusNotFound, "NOT_FOUND", "resource not found")
	case errors.Is(err, canada28.ErrBettingClosed), errors.Is(err, draw.ErrInvalidTransition):
		api.WriteError(w, r, http.StatusConflict, "INVALID_STATE", strings.TrimSpace(err.Error()))
	default:
		api.WriteError(w, r, http.StatusBadRequest, api.CodeValidationFailed, strings.TrimSpace(err.Error()))
	}
}
