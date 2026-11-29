package gateway

import (
	"net/http"
	"strings"

	"bcgame/internal/api"
	"bcgame/internal/racing"
)

// RegisterRacing registers the racing player API: reading a round, placing a bet
// and reading a bet. The authorizeOperations parameter is retired for the same
// reason as RegisterAviator's — the operator lifecycle now belongs to
// RegisterRacingAdmin, behind an admin identity a player session cannot fake.
func RegisterRacing(mux *http.ServeMux, service *racing.Service, authenticate func(http.Handler) http.Handler, authorizeOperations func(*http.Request) bool) {
	requireOperatorAuthoriser("racing", authorizeOperations)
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
}

func requireRacing(w http.ResponseWriter, r *http.Request, service *racing.Service) bool {
	if service == nil {
		api.WriteError(w, r, http.StatusServiceUnavailable, api.CodeUnavailable, "racing service is not configured")
		return false
	}
	return true
}
