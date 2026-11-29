package gateway

import (
	"net/http"
	"strings"

	"bcgame/internal/api"
	"bcgame/internal/racing"
)

// RegisterRacing registers the racing player API and, when
// authorizeOperations is non-nil, the operational lifecycle API. It is
// intentionally independent from RegisterAviator and server.go.
func RegisterRacing(mux *http.ServeMux, service *racing.Service, authenticate func(http.Handler) http.Handler, authorizeOperations func(*http.Request) bool) {
	if mux == nil {
		return
	}
	register := func(pattern string, handler http.HandlerFunc) {
		mux.Handle(pattern, wrapGameHandler(authenticate, handler))
	}
	register("GET /v1/racing/rounds/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !requireRacing(w, r, service) {
			return
		}
		identity := gameIdentity(w, r)
		if identity == nil {
			return
		}
		round, err := service.GetRound(r.Context(), identity.TenantID, r.PathValue("id"))
		if err != nil {
			writeGameError(w, r, err, racing.ErrRoundNotFound, racing.ErrInvalidTransition)
			return
		}
		api.WriteData(w, r, http.StatusOK, round)
	})
	register("POST /v1/racing/rounds/{id}/bets", func(w http.ResponseWriter, r *http.Request) {
		if !requireRacing(w, r, service) {
			return
		}
		identity := gameIdentity(w, r)
		if identity == nil {
			return
		}
		var payload struct {
			AmountMinor int64  `json:"amount_minor"`
			Currency    string `json:"currency"`
			Market      string `json:"market"`
			Selection   string `json:"selection"`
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
		bet, err := service.PlaceBet(r.Context(), racing.BetRequest{
			TenantID: identity.TenantID, UserID: identity.UserID, RoundID: r.PathValue("id"),
			Currency: payload.Currency, StakeMinor: payload.AmountMinor, Market: payload.Market,
			Selection: payload.Selection, IdempotencyKey: key,
		})
		if err != nil {
			writeGameError(w, r, err, racing.ErrInvalidInput, racing.ErrIdempotencyConflict, racing.ErrRoundNotFound, racing.ErrBettingClosed, racing.ErrRoundVoided, racing.ErrWalletNotConfigured, racing.ErrGameCatalogNotConfigured)
			return
		}
		api.WriteData(w, r, http.StatusCreated, bet)
	})
	register("GET /v1/racing/bets/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !requireRacing(w, r, service) {
			return
		}
		identity := gameIdentity(w, r)
		if identity == nil {
			return
		}
		bet, err := service.GetBet(r.Context(), identity.TenantID, identity.UserID, r.PathValue("id"))
		if err != nil {
			writeGameError(w, r, err, racing.ErrBetNotFound)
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
				api.WriteError(w, r, http.StatusForbidden, api.CodeForbidden, "racing operation permission is required")
				return
			}
			next(w, r)
		}
	}
	mux.Handle("POST /v1/racing/rounds", wrapGameHandler(authenticate, operations(func(w http.ResponseWriter, r *http.Request) {
		if !requireRacing(w, r, service) {
			return
		}
		identity := gameIdentity(w, r)
		if identity == nil {
			return
		}
		var input racing.CreateRoundInput
		if err := decodeJSON(w, r, &input); err != nil {
			writeDecodeError(w, r, err)
			return
		}
		input.TenantID = identity.TenantID
		round, err := service.CreateRound(r.Context(), input)
		if err != nil {
			writeGameError(w, r, err, racing.ErrInvalidInput)
			return
		}
		api.WriteData(w, r, http.StatusCreated, round)
	})))
	registerOperation := func(action string, handler func(http.ResponseWriter, *http.Request, string)) {
		mux.Handle("POST /v1/racing/rounds/{id}/"+action, wrapGameHandler(authenticate, operations(func(w http.ResponseWriter, r *http.Request) {
			if !requireRacing(w, r, service) {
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
			writeGameError(w, r, err, racing.ErrInvalidTransition)
			return
		}
		api.WriteData(w, r, http.StatusOK, round)
	})
	registerOperation("reveal", func(w http.ResponseWriter, r *http.Request, tenantID string) {
		round, err := service.Reveal(r.Context(), tenantID, r.PathValue("id"))
		if err != nil {
			writeGameError(w, r, err, racing.ErrInvalidTransition)
			return
		}
		api.WriteData(w, r, http.StatusOK, round)
	})
	registerOperation("settle", func(w http.ResponseWriter, r *http.Request, tenantID string) {
		stats, err := service.SettleRound(r.Context(), tenantID, r.PathValue("id"))
		if err != nil {
			writeGameError(w, r, err, racing.ErrInvalidTransition, racing.ErrIncompleteBet, racing.ErrRoundVoided, racing.ErrWalletNotConfigured)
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
			writeGameError(w, r, err, racing.ErrInvalidInput, racing.ErrInvalidTransition, racing.ErrWalletNotConfigured)
			return
		}
		api.WriteData(w, r, http.StatusOK, round)
	})
}

func requireRacing(w http.ResponseWriter, r *http.Request, service *racing.Service) bool {
	if service == nil {
		api.WriteError(w, r, http.StatusServiceUnavailable, api.CodeUnavailable, "racing service is not configured")
		return false
	}
	return true
}
