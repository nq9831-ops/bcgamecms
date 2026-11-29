package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"bcgame/internal/api"
	"bcgame/internal/aviator"
	"bcgame/internal/draw"

	"github.com/jackc/pgx/v5"
)

// AviatorAdminDeps carries what the operator API needs beyond the kernel.
// Authenticate is mandatory: it is the middleware that installs a *server-side*
// identity, so a caller can never name its own tenant or actor. Authorize is an
// optional second gate on top of the admin bearer token; a nil Authorize denies,
// because leaving the gate out must never quietly widen access. Draws and Vault
// are only needed by the sealed-result preview, and they come as a pair.
type AviatorAdminDeps struct {
	Authenticate func(http.Handler) http.Handler
	Authorize    func(*http.Request) bool
	Draws        *draw.Store
	Vault        *draw.Vault
}

// RegisterAviatorAdmin mounts the Aviator round lifecycle under an operator
// identity: create, close betting, reveal, settle and void. These routes used to
// live inside RegisterAviator behind the player session middleware, where the
// only production caller passed a nil authoriser, so the whole lifecycle was
// never reachable and no one could open a round without writing SQL by hand.
// Keeping them on a separate /v1/admin prefix means a player bearer token cannot
// address them at all.
func RegisterAviatorAdmin(mux *http.ServeMux, service *aviator.Service, deps AviatorAdminDeps) error {
	routes, err := newGameAdminRoutes(mux, "Aviator", gameAdminRoutes{
		prefix:       "/v1/admin/aviator/rounds",
		gameID:       aviator.GameID,
		gameLabel:    "Aviator",
		permission:   "aviator operation permission is required",
		authenticate: deps.Authenticate,
		authorize:    deps.Authorize,
		draws:        deps.Draws,
		vault:        deps.Vault,
		available: func(w http.ResponseWriter, r *http.Request) bool {
			return requireAviator(w, r, service)
		},
	})
	if err != nil {
		return err
	}
	routes.post("", func(w http.ResponseWriter, r *http.Request, identity api.Identity) {
		var payload aviatorCreateRoundRequest
		if !decodeGameAdminJSON(w, r, &payload) {
			return
		}
		// The tenant is whatever the admin middleware proved, never what the body
		// asked for; the reserved keys above already rejected a body that tried.
		input := payload.CreateRoundInput
		input.TenantID = identity.TenantID
		round, err := service.CreateRound(r.Context(), input)
		if err != nil {
			// ErrRoundNotFound on a create means the id is already held by the other
			// game: the kernel reports it as missing so round ids never disclose who
			// owns them.
			writeGameError(w, r, err, aviator.ErrInvalidInput, aviator.ErrRoundNotFound, aviator.ErrIdempotencyConflict)
			return
		}
		api.WriteData(w, r, http.StatusCreated, round)
	})
	routes.roundOperation("close", func(w http.ResponseWriter, r *http.Request, tenantID, _ string) {
		round, err := service.CloseBetting(r.Context(), tenantID, r.PathValue("id"))
		if err != nil {
			writeGameError(w, r, err, gameAdminTransitionErrors(aviator.ErrRoundNotFound, aviator.ErrInvalidTransition)...)
			return
		}
		api.WriteData(w, r, http.StatusOK, round)
	})
	routes.roundOperation("reveal", func(w http.ResponseWriter, r *http.Request, tenantID, _ string) {
		round, err := service.Reveal(r.Context(), tenantID, r.PathValue("id"))
		if err != nil {
			writeGameError(w, r, err, gameAdminTransitionErrors(aviator.ErrRoundNotFound, aviator.ErrInvalidTransition)...)
			return
		}
		api.WriteData(w, r, http.StatusOK, round)
	})
	routes.roundOperation("settle", func(w http.ResponseWriter, r *http.Request, tenantID, _ string) {
		stats, err := service.SettleRound(r.Context(), tenantID, r.PathValue("id"))
		if err != nil {
			writeGameError(w, r, err, gameAdminTransitionErrors(aviator.ErrRoundNotFound, aviator.ErrInvalidTransition,
				aviator.ErrIncompleteBet, aviator.ErrRoundVoided, aviator.ErrWalletNotConfigured)...)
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
			writeGameError(w, r, err, gameAdminTransitionErrors(aviator.ErrRoundNotFound, aviator.ErrInvalidTransition,
				aviator.ErrInvalidInput, aviator.ErrInvalidTransition, aviator.ErrWalletNotConfigured,
				draw.ErrRefunderNotConfigured)...)
			return
		}
		api.WriteData(w, r, http.StatusOK, round)
	})
	return routes.mountVaultPreview()
}

// gameAdminTransitionErrors completes a per-game sentinel list with the ones the
// shared draw store raises. The lifecycle routes forward straight through to that
// store, so a game's own sentinels alone leave "too early", "already closed" and a
// misspelled round id unmapped: they would surface as a bare 500 instead of the
// 409/404 an operator needs to see which step failed.
func gameAdminTransitionErrors(gameSentinels ...error) []error {
	return append([]error{
		draw.ErrInvalidTransition, draw.ErrInvalidInput, draw.ErrCommitmentMismatch,
	}, gameSentinels...)
}

// aviatorCreateRoundRequest is the operator create body. It reuses the kernel
// input verbatim, except that the identity-bearing keys are shadowed by a type
// that refuses every value: an operator must not be able to write a round into a
// tenant the admin middleware did not grant, nor to sign the action as someone
// else.
type aviatorCreateRoundRequest struct {
	aviator.CreateRoundInput
	TenantID gameAdminReservedField `json:"tenant_id"`
	UserID   gameAdminReservedField `json:"user_id"`
	Actor    gameAdminReservedField `json:"actor"`
}

// gameAdminRoutes is the transport shell shared by both round-lifecycle operator
// APIs. Keeping identity resolution, the authoriser, the strict body decoder and
// the vault preview in one place is what stops the two games' security rules from
// drifting apart as they are edited independently.
type gameAdminRoutes struct {
	mux          *http.ServeMux
	prefix       string
	gameID       string
	gameLabel    string
	permission   string
	authenticate func(http.Handler) http.Handler
	authorize    func(*http.Request) bool
	draws        *draw.Store
	vault        *draw.Vault
	// available reports whether the game kernel is assembled. It runs after the
	// identity and authorisation gates, so an unauthorised caller still gets 401 or
	// 403 rather than learning anything about the deployment.
	available func(http.ResponseWriter, *http.Request) bool
}

func newGameAdminRoutes(mux *http.ServeMux, name string, routes gameAdminRoutes) (gameAdminRoutes, error) {
	switch {
	case mux == nil:
		return gameAdminRoutes{}, fmt.Errorf("gateway: nil mux for %s admin routes", name)
	case routes.authenticate == nil:
		return gameAdminRoutes{}, fmt.Errorf("gateway: %s admin routes require the admin authenticator", name)
	case (routes.draws == nil) != (routes.vault == nil):
		return gameAdminRoutes{}, fmt.Errorf("gateway: %s vault preview requires both the draw store and the vault", name)
	case routes.available == nil:
		return gameAdminRoutes{}, fmt.Errorf("gateway: %s admin routes require a kernel availability check", name)
	}
	routes.mux = mux
	return routes, nil
}

// operator builds the middleware order every operator route runs: the admin
// guard first, then the server-installed identity, then the authorisation gate.
// All three are evaluated before any handler, so a rejected caller never reaches
// the kernel, the database or the vault.
func (g gameAdminRoutes) operator(next func(http.ResponseWriter, *http.Request, api.Identity)) http.Handler {
	return g.authenticate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		identity := gameIdentity(w, r)
		if identity == nil {
			return
		}
		if g.authorize == nil || !g.authorize(r) {
			api.WriteError(w, r, http.StatusForbidden, api.CodeForbidden, g.permission)
			return
		}
		next(w, r, *identity)
	}))
}

// post mounts a lifecycle route. The kernel availability check is part of it, not
// up to each handler, so a game that was never assembled answers 503 instead of
// dereferencing a nil service.
func (g gameAdminRoutes) post(suffix string, next func(http.ResponseWriter, *http.Request, api.Identity)) {
	g.readOnlyRoute(suffix, func(w http.ResponseWriter, r *http.Request, identity api.Identity) {
		if !g.available(w, r) {
			return
		}
		next(w, r, identity)
	})
}

// readOnlyRoute mounts an operator route that needs no game kernel: the vault
// preview reads the shared draws tables directly, so it stays available even for
// a game whose service is switched off.
func (g gameAdminRoutes) readOnlyRoute(suffix string, next func(http.ResponseWriter, *http.Request, api.Identity)) {
	g.mux.Handle("POST "+g.prefix+suffix, g.operator(next))
}

// roundOperation registers a per-round action and hands the handler the tenant
// and actor that the server proved, so no handler reads them from the request.
func (g gameAdminRoutes) roundOperation(action string, next func(http.ResponseWriter, *http.Request, string, string)) {
	g.post("/{id}/"+action, func(w http.ResponseWriter, r *http.Request, identity api.Identity) {
		next(w, r, identity.TenantID, identity.UserID)
	})
}

// mountVaultPreview installs the independently password-gated peek, and only when
// this deployment actually configured a vault. A gateway without one gets no
// route, not a route that fails.
func (g gameAdminRoutes) mountVaultPreview() error {
	if g.draws == nil {
		return nil
	}
	g.readOnlyRoute("/{id}/vault-preview", func(w http.ResponseWriter, r *http.Request, identity api.Identity) {
		var payload struct {
			Password string `json:"password"`
			Reason   string `json:"reason"`
		}
		if !decodeGameAdminJSON(w, r, &payload) {
			return
		}
		roundID := r.PathValue("id")
		sealed, err := g.draws.GetDraw(r.Context(), identity.TenantID, roundID)
		if errors.Is(err, pgx.ErrNoRows) {
			api.WriteError(w, r, http.StatusNotFound, api.CodeNotFound, "round not found")
			return
		}
		if err != nil {
			api.WriteError(w, r, http.StatusInternalServerError, api.CodeInternal, "vault preview failed")
			return
		}
		// Both games share the draws table, so the round has to belong to this one
		// before a single byte of sealed material is requested. Checked ahead of the
		// vault, otherwise probing another game's rounds would consume this
		// operator's lockout budget.
		if sealed.GameID != g.gameID {
			api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed,
				fmt.Sprintf("round is not %s", g.gameLabel))
			return
		}
		preview, err := g.vault.Preview(r.Context(), draw.VaultRequest{
			Actor: identity.UserID, TenantID: identity.TenantID, DrawID: roundID,
			IP: r.RemoteAddr, Reason: payload.Reason, Password: payload.Password,
		})
		if err != nil {
			writeGameVaultPreviewError(w, r, err)
			return
		}
		api.WriteData(w, r, http.StatusOK, preview)
	})
	return nil
}

// writeGameVaultPreviewError maps the vault's sentinels onto the wire. The reason
// is deliberately not validated here: the vault records an invalid_request audit
// row for it, and a gateway-side check would silently drop that trail.
func writeGameVaultPreviewError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, draw.ErrVaultPassword):
		api.WriteError(w, r, http.StatusUnauthorized, "VAULT_AUTH_FAILED", "invalid vault password")
	case errors.Is(err, draw.ErrVaultLocked):
		api.WriteError(w, r, http.StatusTooManyRequests, "VAULT_LOCKED", "vault is temporarily locked")
	case errors.Is(err, draw.ErrVaultNotConfigured):
		api.WriteError(w, r, http.StatusServiceUnavailable, "VAULT_NOT_CONFIGURED", "draw vault is not configured")
	case errors.Is(err, draw.ErrInvalidInput):
		api.WriteError(w, r, http.StatusBadRequest, api.CodeBadRequest, "reason and password are required for a vault preview")
	case errors.Is(err, draw.ErrCommitmentMismatch):
		api.WriteError(w, r, http.StatusConflict, "COMMITMENT_MISMATCH", "sealed result does not match the commitment")
	case errors.Is(err, pgx.ErrNoRows):
		api.WriteError(w, r, http.StatusNotFound, api.CodeNotFound, "round not found")
	default:
		api.WriteError(w, r, http.StatusInternalServerError, api.CodeInternal, "vault preview failed")
	}
}

// gameAdminReservedField rejects any JSON value. Used as the type of identity
// keys that the server supplies itself, so their presence in a body is a client
// error rather than a silently ignored override.
type gameAdminReservedField struct{}

func (gameAdminReservedField) UnmarshalJSON([]byte) error {
	return errors.New("gateway: this field is set by the server, not the caller")
}

// decodeGameAdminJSON is the strict operator-body decoder: unknown keys are
// rejected, reserved identity keys are rejected by their type, and a body that
// carries more than one JSON object is refused rather than half-read.
func decodeGameAdminJSON(w http.ResponseWriter, r *http.Request, target any) bool {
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

// requireOperatorAuthoriser keeps the player-facing registrars honest. Their
// authenticate middleware resolves a player session, which proves only that the
// caller is some player; treating it as an operator gate is exactly how the
// lifecycle routes would end up callable by anyone with an account. The operator
// API lives in RegisterAviatorAdmin and RegisterRacingAdmin instead.
func requireOperatorAuthoriser(name string, authorizeOperations func(*http.Request) bool) {
	if authorizeOperations != nil {
		panic("gateway: " + strings.TrimSpace(name) +
			" operator routes must be mounted with RegisterAviatorAdmin/RegisterRacingAdmin, not the player registrar")
	}
}
