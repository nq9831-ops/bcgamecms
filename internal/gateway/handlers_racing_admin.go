package gateway

import (
	"net/http"

	"bcgame/internal/api"
	"bcgame/internal/draw"
	"bcgame/internal/racing"
)

// RacingAdminDeps mirrors AviatorAdminDeps. See that type for what each field
// guarantees; the two games share the operator transport in
// handlers_aviator_admin.go deliberately, so their access rules stay identical.
type RacingAdminDeps struct {
	Authenticate func(http.Handler) http.Handler
	Authorize    func(*http.Request) bool
	Draws        *draw.Store
	Vault        *draw.Vault
}

// RegisterRacingAdmin mounts the Lucky Racing round lifecycle under an operator
// identity. The catalogue key is racing.GameID ("lucky-racing"), which is what the
// vault preview checks, because racing rounds and aviator rounds share the draws
// table and only the game_id distinguishes them.
func RegisterRacingAdmin(mux *http.ServeMux, service *racing.Service, deps RacingAdminDeps) error {
	routes, err := newGameAdminRoutes(mux, "Racing", gameAdminRoutes{
		prefix:       "/v1/admin/racing/rounds",
		gameID:       racing.GameID,
		gameLabel:    "Lucky Racing",
		permission:   "racing operation permission is required",
		authenticate: deps.Authenticate,
		authorize:    deps.Authorize,
		draws:        deps.Draws,
		vault:        deps.Vault,
		available: func(w http.ResponseWriter, r *http.Request) bool {
			return requireRacing(w, r, service)
		},
	})
	if err != nil {
		return err
	}
	routes.post("", func(w http.ResponseWriter, r *http.Request, identity api.Identity) {
		var payload racingCreateRoundRequest
		if !decodeGameAdminJSON(w, r, &payload) {
			return
		}
		input := payload.CreateRoundInput
		input.TenantID = identity.TenantID
		round, err := service.CreateRound(r.Context(), input)
		if err != nil {
			// ErrRoundNotFound on a create means the id is already held by the other
			// game: the kernel reports it as missing so round ids never disclose
			// which game owns them.
			writeGameError(w, r, err, racing.ErrInvalidInput, racing.ErrRoundNotFound,
				racing.ErrIdempotencyConflict)
			return
		}
		api.WriteData(w, r, http.StatusCreated, round)
	})
	routes.roundOperation("close", func(w http.ResponseWriter, r *http.Request, tenantID, _ string) {
		round, err := service.CloseBetting(r.Context(), tenantID, r.PathValue("id"))
		if err != nil {
			// gameAdminTransitionErrors carries the shared draws-store sentinels:
			// the kernel forwards them verbatim, so a round closed before its
			// betting_closes_at reads as a retryable 409 instead of a gateway fault.
			writeGameError(w, r, err, gameAdminTransitionErrors(racing.ErrRoundNotFound, racing.ErrInvalidTransition)...)
			return
		}
		api.WriteData(w, r, http.StatusOK, round)
	})
	routes.roundOperation("reveal", func(w http.ResponseWriter, r *http.Request, tenantID, _ string) {
		round, err := service.Reveal(r.Context(), tenantID, r.PathValue("id"))
		if err != nil {
			writeGameError(w, r, err, gameAdminTransitionErrors(racing.ErrRoundNotFound, racing.ErrInvalidTransition)...)
			return
		}
		api.WriteData(w, r, http.StatusOK, round)
	})
	routes.roundOperation("settle", func(w http.ResponseWriter, r *http.Request, tenantID, _ string) {
		stats, err := service.SettleRound(r.Context(), tenantID, r.PathValue("id"))
		if err != nil {
			writeGameError(w, r, err, gameAdminTransitionErrors(racing.ErrRoundNotFound, racing.ErrInvalidTransition,
				racing.ErrIncompleteBet, racing.ErrRoundVoided, racing.ErrWalletNotConfigured)...)
			return
		}
		api.WriteData(w, r, http.StatusOK, stats)
	})
	routes.roundOperation("void", func(w http.ResponseWriter, r *http.Request, tenantID, _ string) {
		var payload struct {
			Reason string `json:"reason"`
		}
		if !decodeGameAdminJSON(w, r, &payload) {
			return
		}
		round, err := service.Void(r.Context(), tenantID, r.PathValue("id"), payload.Reason)
		if err != nil {
			writeGameError(w, r, err, gameAdminTransitionErrors(racing.ErrRoundNotFound, racing.ErrInvalidTransition,
				racing.ErrInvalidInput, racing.ErrWalletNotConfigured, draw.ErrRefunderNotConfigured)...)
			return
		}
		api.WriteData(w, r, http.StatusOK, round)
	})
	return routes.mountVaultPreview()
}

// racingCreateRoundRequest shadows the identity-bearing keys, exactly as the
// aviator create body does. racer_count stays caller-supplied: it is race
// configuration, not an authority claim.
type racingCreateRoundRequest struct {
	racing.CreateRoundInput
	TenantID gameAdminReservedField `json:"tenant_id"`
	UserID   gameAdminReservedField `json:"user_id"`
	Actor    gameAdminReservedField `json:"actor"`
}
