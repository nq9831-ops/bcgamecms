package gateway

import (
	"errors"
	"net/http"
	"strings"

	"bcgame/internal/api"
	"bcgame/internal/aviator"
	"bcgame/internal/gamecatalog"
)

// RegisterAviator registers the aviator player API and, when
// authorizeOperations is non-nil, the operational lifecycle API. The caller
// owns middleware composition; a nil authenticate wrapper still fails closed
// because every handler requires an API identity.
func RegisterAviator(mux *http.ServeMux, service *aviator.Service, authenticate func(http.Handler) http.Handler, authorizeOperations func(*http.Request) bool) {
	if mux == nil {
		return
	}
	register := func(pattern string, handler http.HandlerFunc) {
		mux.Handle(pattern, wrapGameHandler(authenticate, handler))
	}
	register("GET /v1/aviator/rounds/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !requireAviator(w, r, service) {
			return
		}
		identity := gameIdentity(w, r)
		if identity == nil {
			return
		}
		round, err := service.GetRound(r.Context(), identity.TenantID, r.PathValue("id"))
		if err != nil {
			writeGameError(w, r, err, aviator.ErrInvalidInput, aviator.ErrRoundNotFound, aviator.ErrBettingClosed, aviator.ErrRoundVoided, aviator.ErrInvalidTransition, aviator.ErrWalletNotConfigured)
			return
		}
		api.WriteData(w, r, http.StatusOK, round)
	})
	register("POST /v1/aviator/rounds/{id}/bets", func(w http.ResponseWriter, r *http.Request) {
		if !requireAviator(w, r, service) {
			return
		}
		identity := gameIdentity(w, r)
		if identity == nil {
			return
		}
		var payload struct {
			AmountMinor int64  `json:"amount_minor"`
			Currency    string `json:"currency"`
		}
		if err := decodeJSON(w, r, &payload); err != nil {
			writeDecodeError(w, r, err)
			return
		}
		key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		if key == "" {
			api.WriteError(w, r, http.StatusBadRequest, api.CodeBadRequest, "Idempotency-Key header is required")
			return
		}
		bet, err := service.PlaceBet(r.Context(), aviator.BetRequest{
			TenantID: identity.TenantID, UserID: identity.UserID, RoundID: r.PathValue("id"),
			Currency: payload.Currency, StakeMinor: payload.AmountMinor, IdempotencyKey: key,
		})
		if err != nil {
			writeGameError(w, r, err, aviator.ErrInvalidInput, aviator.ErrIdempotencyConflict, aviator.ErrRoundNotFound, aviator.ErrBettingClosed, aviator.ErrRoundVoided, aviator.ErrWalletNotConfigured, aviator.ErrGameCatalogNotConfigured)
			return
		}
		api.WriteData(w, r, http.StatusCreated, bet)
	})
	register("POST /v1/aviator/bets/{id}/cashout", func(w http.ResponseWriter, r *http.Request) {
		if !requireAviator(w, r, service) {
			return
		}
		identity := gameIdentity(w, r)
		if identity == nil {
			return
		}
		bet, err := service.Cashout(r.Context(), identity.TenantID, identity.UserID, r.PathValue("id"))
		if err != nil {
			writeGameError(w, r, err, aviator.ErrInvalidInput, aviator.ErrBetNotFound, aviator.ErrBettingClosed, aviator.ErrRoundCrashed, aviator.ErrRoundVoided, aviator.ErrInvalidTransition, aviator.ErrWalletNotConfigured)
			return
		}
		api.WriteData(w, r, http.StatusOK, bet)
	})
	register("GET /v1/aviator/bets/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !requireAviator(w, r, service) {
			return
		}
		identity := gameIdentity(w, r)
		if identity == nil {
			return
		}
		bet, err := service.GetBet(r.Context(), identity.TenantID, identity.UserID, r.PathValue("id"))
		if err != nil {
			writeGameError(w, r, err, aviator.ErrBetNotFound)
			return
		}
		api.WriteData(w, r, http.StatusOK, bet)
	})

	if authorizeOperations == nil {
		return
	}
	operations := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !authorizeOperations(r) {
				api.WriteError(w, r, http.StatusForbidden, api.CodeForbidden, "aviator operation permission is required")
				return
			}
			next(w, r)
		}
	}
	mux.Handle("POST /v1/aviator/rounds", wrapGameHandler(authenticate, operations(func(w http.ResponseWriter, r *http.Request) {
		if !requireAviator(w, r, service) {
			return
		}
		identity := gameIdentity(w, r)
		if identity == nil {
			return
		}
		var input aviator.CreateRoundInput
		if err := decodeJSON(w, r, &input); err != nil {
			writeDecodeError(w, r, err)
			return
		}
		input.TenantID = identity.TenantID
		round, err := service.CreateRound(r.Context(), input)
		if err != nil {
			writeGameError(w, r, err, aviator.ErrInvalidInput)
			return
		}
		api.WriteData(w, r, http.StatusCreated, round)
	})))
	registerOperation := func(action string, handler func(http.ResponseWriter, *http.Request, string)) {
		mux.Handle("POST /v1/aviator/rounds/{id}/"+action, wrapGameHandler(authenticate, operations(func(w http.ResponseWriter, r *http.Request) {
			if !requireAviator(w, r, service) {
				return
			}
			identity := gameIdentity(w, r)
			if identity == nil {
				return
			}
			handler(w, r, identity.TenantID)
		})))
	}
	registerOperation("close", func(w http.ResponseWriter, r *http.Request, tenantID string) {
		round, err := service.CloseBetting(r.Context(), tenantID, r.PathValue("id"))
		if err != nil {
			writeGameError(w, r, err, aviator.ErrInvalidTransition)
			return
		}
		api.WriteData(w, r, http.StatusOK, round)
	})
	registerOperation("reveal", func(w http.ResponseWriter, r *http.Request, tenantID string) {
		round, err := service.Reveal(r.Context(), tenantID, r.PathValue("id"))
		if err != nil {
			writeGameError(w, r, err, aviator.ErrInvalidTransition)
			return
		}
		api.WriteData(w, r, http.StatusOK, round)
	})
	registerOperation("settle", func(w http.ResponseWriter, r *http.Request, tenantID string) {
		stats, err := service.SettleRound(r.Context(), tenantID, r.PathValue("id"))
		if err != nil {
			writeGameError(w, r, err, aviator.ErrInvalidTransition, aviator.ErrIncompleteBet, aviator.ErrRoundVoided, aviator.ErrWalletNotConfigured)
			return
		}
		api.WriteData(w, r, http.StatusOK, stats)
	})
	registerOperation("void", func(w http.ResponseWriter, r *http.Request, tenantID string) {
		var payload struct {
			Reason string `json:"reason"`
		}
		if err := decodeJSON(w, r, &payload); err != nil {
			writeDecodeError(w, r, err)
			return
		}
		round, err := service.Void(r.Context(), tenantID, r.PathValue("id"), payload.Reason)
		if err != nil {
			writeGameError(w, r, err, aviator.ErrInvalidInput, aviator.ErrInvalidTransition, aviator.ErrWalletNotConfigured)
			return
		}
		api.WriteData(w, r, http.StatusOK, round)
	})
}

func requireAviator(w http.ResponseWriter, r *http.Request, service *aviator.Service) bool {
	if service == nil {
		api.WriteError(w, r, http.StatusServiceUnavailable, api.CodeUnavailable, "aviator service is not configured")
		return false
	}
	return true
}

// Shared transport helpers keep both independent registrar files consistent.
func wrapGameHandler(authenticate func(http.Handler) http.Handler, next http.Handler) http.Handler {
	if authenticate != nil {
		return authenticate(next)
	}
	return next
}

func gameIdentity(w http.ResponseWriter, r *http.Request) *api.Identity {
	identity, ok := api.IdentityFromContext(r.Context())
	if !ok || identity.TenantID == "" || identity.UserID == "" {
		api.WriteError(w, r, http.StatusUnauthorized, api.CodeUnauthenticated, "authenticated identity is required")
		return nil
	}
	return &identity
}

func writeGameError(w http.ResponseWriter, r *http.Request, err error, mapped ...error) {
	// A catalog sentinel means "the backend switched this game off", which the
	// substring classifier below cannot see, so it is resolved explicitly.
	if errors.Is(err, gamecatalog.ErrNotFound) || errors.Is(err, gamecatalog.ErrHidden) ||
		errors.Is(err, gamecatalog.ErrNotAccepting) || errors.Is(err, gamecatalog.ErrInvalidTenant) {
		writeCatalogError(w, r, err)
		return
	}
	for _, target := range mapped {
		if !errors.Is(err, target) {
			continue
		}
		switch {
		case errors.Is(err, target) && isGameNotFound(target):
			api.WriteError(w, r, http.StatusNotFound, api.CodeNotFound, err.Error())
		case errors.Is(err, target) && isGameUnavailable(target):
			api.WriteError(w, r, http.StatusServiceUnavailable, api.CodeUnavailable, err.Error())
		case errors.Is(err, target) && isGameConflict(target):
			api.WriteError(w, r, http.StatusConflict, api.CodeConflict, err.Error())
		default:
			api.WriteError(w, r, http.StatusBadRequest, api.CodeBadRequest, err.Error())
		}
		return
	}
	api.WriteError(w, r, http.StatusInternalServerError, api.CodeInternal, "internal error")
}

func isGameNotFound(err error) bool {
	message := err.Error()
	return strings.Contains(message, "not found")
}

func isGameUnavailable(err error) bool {
	return strings.Contains(err.Error(), "not configured")
}

func isGameConflict(err error) bool {
	message := err.Error()
	return strings.Contains(message, "closed") || strings.Contains(message, "voided") || strings.Contains(message, "crashed") ||
		strings.Contains(message, "invalid state") || strings.Contains(message, "incomplete") || strings.Contains(message, "idempotency")
}
