package gateway

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"bcgame/internal/admin"
	"bcgame/internal/api"
	"bcgame/internal/draw"
	"bcgame/internal/gamecatalog"
	"bcgame/internal/ledger"
	"bcgame/internal/tablegame"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"
)

// TableGameDependencies contains the domain stores used by the baccarat and
// dragon-tiger HTTP adapters. Player routes use Authenticate; privileged round
// creation and vault preview use AdminAuthenticate and optional AdminAuthorize.
// Now and Random are test seams.
type TableGameDependencies struct {
	Rounds            *tablegame.Store
	Ledger            *ledger.Store
	Draws             *draw.Store
	Vault             *draw.Vault
	Authenticate      func(http.Handler) http.Handler
	AdminAuthenticate func(http.Handler) http.Handler
	AdminAuthorize    func(http.Handler) http.Handler
	DefaultTenant     string
	Now               func() time.Time
	Random            io.Reader
}

var (
	errTableGameFamily = errors.New("gateway: table game does not match route family")
	maxTableGameBody   = 1 << 20
)

// tableGameCreationRefunder makes draw compensation fail closed: creation may
// void a draw only while no accepted bet exists, so no refund intent is needed.
type tableGameCreationRefunder struct{}

func (tableGameCreationRefunder) RefundDraw(ctx context.Context, tx pgx.Tx, item draw.Draw, reason string) error {
	var bets int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM bets WHERE tenant_id = $1 AND round_id = $2`, item.TenantID, item.ID).Scan(&bets); err != nil {
		return fmt.Errorf("gateway: check draw compensation bets: %w", err)
	}
	if bets != 0 {
		return fmt.Errorf("gateway: cannot void draw %s with %d accepted bets during creation compensation", item.ID, bets)
	}
	return nil
}

type tableGameHandler struct {
	deps   TableGameDependencies
	family tablegame.GameType
	prefix string
}

// Register installs both table-game route families. The narrower registration
// functions are exported for hosts that mount only one game family.
func Register(mux *http.ServeMux, deps TableGameDependencies) {
	RegisterBaccarat(mux, deps)
	RegisterDragonTiger(mux, deps)
}

// RegisterBaccarat installs the shared baccarat rule family. Classic, speed,
// lucky, and base baccarat IDs are accepted only when the table configuration
// names that exact game.
func RegisterBaccarat(mux *http.ServeMux, deps TableGameDependencies) {
	registerTableGameFamily(mux, deps, tablegame.GameBaccarat, "/v1/baccarat")
}

func registerTableGameFamily(mux *http.ServeMux, deps TableGameDependencies, family tablegame.GameType, prefix string) {
	h := newTableGameHandler(deps, family, prefix)
	mux.Handle("GET "+prefix+"/tables/{table_id}/rounds/current", h.wrap(http.HandlerFunc(h.currentRound)))
	mux.Handle("POST "+prefix+"/rounds/{round_id}/bets", h.wrap(http.HandlerFunc(h.placeBet)))
	mux.Handle("GET "+prefix+"/rounds/{round_id}/result", h.wrap(http.HandlerFunc(h.result)))
	mux.Handle("GET "+prefix+"/tables/{table_id}/road", h.wrap(http.HandlerFunc(h.road)))
	adminPrefix := "/v1/admin/table-games/" + string(family)
	mux.Handle("POST "+adminPrefix+"/tables/{table_id}/rounds", h.adminWrap(http.HandlerFunc(h.createRound)))
	mux.Handle("POST "+adminPrefix+"/rounds/{round_id}/preview", h.adminWrap(http.HandlerFunc(h.preview)))
}

func newTableGameHandler(deps TableGameDependencies, family tablegame.GameType, prefix string) *tableGameHandler {
	if deps.Rounds == nil || deps.Ledger == nil || deps.Draws == nil || deps.Vault == nil {
		panic("gateway: table-game rounds, ledger, draws, and vault are required")
	}
	deps.Draws = deps.Draws.WithRefunder(tableGameCreationRefunder{})
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Random == nil {
		deps.Random = rand.Reader
	}
	return &tableGameHandler{deps: deps, family: family, prefix: prefix}
}

func (h *tableGameHandler) wrap(next http.Handler) http.Handler {
	if h.deps.Authenticate != nil {
		return h.deps.Authenticate(next)
	}
	return next
}

func (h *tableGameHandler) adminWrap(next http.Handler) http.Handler {
	if h.deps.AdminAuthenticate == nil {
		panic("gateway: table-game AdminAuthenticate is required")
	}
	wrapped := http.Handler(next)
	if h.deps.AdminAuthorize != nil {
		wrapped = h.deps.AdminAuthorize(wrapped)
	}
	return h.deps.AdminAuthenticate(wrapped)
}

func (h *tableGameHandler) adminIdentity(w http.ResponseWriter, r *http.Request) (actor, tenantID string, ok bool) {
	actor, ok = admin.ActorFromContext(r.Context())
	if !ok || strings.TrimSpace(actor) == "" {
		api.WriteError(w, r, http.StatusUnauthorized, api.CodeUnauthenticated, "admin authentication required")
		return "", "", false
	}
	tenantID = strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if tenantID == "" {
		tenantID = h.deps.DefaultTenant
	}
	if tenantID == "" {
		api.WriteError(w, r, http.StatusBadRequest, api.CodeValidationFailed, "tenant_id is required")
		return "", "", false
	}
	return actor, tenantID, true
}

func (h *tableGameHandler) identity(w http.ResponseWriter, r *http.Request) (api.Identity, bool) {
	identity, ok := api.IdentityFromContext(r.Context())
	if !ok || identity.TenantID == "" || identity.UserID == "" {
		api.WriteError(w, r, http.StatusUnauthorized, api.CodeUnauthenticated, "authentication required")
		return api.Identity{}, false
	}
	return identity, true
}

func (h *tableGameHandler) validateFamily(gameID string) error {
	resolved, err := tablegame.ResolveGame(gameID)
	if err != nil {
		return err
	}
	if resolved != h.family {
		return errTableGameFamily
	}
	return nil
}

type createTableRoundPayload struct {
	RoundID  string     `json:"round_id,omitempty"`
	GameID   string     `json:"game_id"`
	RoundNo  int64      `json:"round_no,omitempty"`
	OpenedAt *time.Time `json:"opened_at,omitempty"`
	LockAt   *time.Time `json:"lock_at,omitempty"`
	DrawAt   *time.Time `json:"draw_at,omitempty"`
}

func (h *tableGameHandler) createRound(w http.ResponseWriter, r *http.Request) {
	_, tenantID, ok := h.adminIdentity(w, r)
	if !ok {
		return
	}
	var payload createTableRoundPayload
	if !decodeTableGameJSON(w, r, &payload) {
		return
	}
	if err := h.validateFamily(payload.GameID); err != nil {
		writeTableGameError(w, r, err)
		return
	}
	now := h.deps.Now().UTC()
	openedAt := now.Add(-time.Second)
	if payload.OpenedAt != nil {
		openedAt = payload.OpenedAt.UTC()
	}
	lockAt := now.Add(30 * time.Second)
	if payload.LockAt != nil {
		lockAt = payload.LockAt.UTC()
	}
	drawAt := lockAt
	if payload.DrawAt != nil {
		drawAt = payload.DrawAt.UTC()
	}
	if !openedAt.Before(now) {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "opened_at must be in the past")
		return
	}
	if lockAt.Before(openedAt) || drawAt.Before(lockAt) {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "round schedule is invalid")
		return
	}
	roundID := strings.TrimSpace(payload.RoundID)
	if roundID == "" {
		roundID = ulid.Make().String()
	}
	roundNo := payload.RoundNo
	if roundNo == 0 {
		current, err := h.deps.Rounds.CurrentRound(r.Context(), tenantID, r.PathValue("table_id"))
		switch {
		case err == nil:
			roundNo = current.RoundNo + 1
		case errors.Is(err, tablegame.ErrRoundNotFound):
			roundNo = 1
		default:
			writeTableGameError(w, r, err)
			return
		}
	}
	if roundNo <= 0 {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "round_no must be positive")
		return
	}

	resolved, _ := tablegame.ResolveGame(payload.GameID)
	generated, err := tablegame.GenerateDraw(resolved, h.deps.Random)
	if err != nil {
		writeTableGameError(w, r, err)
		return
	}
	resultJSON, err := json.Marshal(generated)
	if err != nil {
		writeTableGameError(w, r, err)
		return
	}
	round, err := h.deps.Rounds.CreateRound(r.Context(), tablegame.RoundSpec{
		ID: roundID, TenantID: tenantID, TableID: r.PathValue("table_id"), GameID: payload.GameID,
		RoundNo: roundNo, OpenedAt: openedAt, LockAt: lockAt, DrawAt: drawAt,
	})
	if err != nil {
		writeTableGameError(w, r, err)
		return
	}
	committed, err := h.deps.Draws.CreateDraw(r.Context(), draw.CreateDrawInput{
		ID: roundID, TenantID: tenantID, GameID: payload.GameID, TableID: round.TableID,
		PeriodNo: roundNo, RoundNo: roundNo, Result: string(resultJSON),
		BettingOpensAt: openedAt, BettingClosesAt: lockAt, DrawAt: drawAt,
	})
	if err != nil {
		h.compensateRoundCreation(r.Context(), w, r, tenantID, roundID, false, err)
		return
	}
	committed, err = h.deps.Draws.Commit(r.Context(), tenantID, roundID)
	if err != nil {
		h.compensateRoundCreation(r.Context(), w, r, tenantID, roundID, true, err)
		return
	}
	round, err = h.deps.Rounds.OpenRound(r.Context(), tenantID, roundID)
	if err != nil {
		h.compensateRoundCreation(r.Context(), w, r, tenantID, roundID, true, err)
		return
	}
	api.WriteData(w, r, http.StatusCreated, tableRoundData(round, committed.Commitment, false))
}

func (h *tableGameHandler) compensateRoundCreation(ctx context.Context, w http.ResponseWriter, r *http.Request, tenantID, roundID string, drawCreated bool, cause error) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	errs := []error{cause}
	if _, err := h.deps.Rounds.VoidRound(cleanupCtx, h.deps.Ledger, tenantID, roundID); err != nil {
		errs = append(errs, fmt.Errorf("gateway: compensate round: %w", err))
	}
	if drawCreated {
		if _, err := h.deps.Draws.Void(cleanupCtx, tenantID, roundID, "round creation failed"); err != nil {
			errs = append(errs, fmt.Errorf("gateway: compensate draw: %w", err))
		}
	}
	writeTableGameError(w, r, errors.Join(errs...))
}

func (h *tableGameHandler) currentRound(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.identity(w, r)
	if !ok {
		return
	}
	round, err := h.deps.Rounds.CurrentRound(r.Context(), identity.TenantID, r.PathValue("table_id"))
	if err != nil {
		writeTableGameError(w, r, err)
		return
	}
	if err := h.validateFamily(round.GameID); err != nil {
		writeTableGameError(w, r, err)
		return
	}
	committed, err := h.deps.Draws.GetDraw(r.Context(), identity.TenantID, round.ID)
	if err != nil {
		writeTableGameError(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, tableRoundData(round, committed.Commitment, false))
}

type placeTableBetPayload struct {
	Selection  string `json:"selection"`
	StakeMinor int64  `json:"stake_minor"`
}

func (h *tableGameHandler) placeBet(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.identity(w, r)
	if !ok {
		return
	}
	idempotencyKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if idempotencyKey == "" {
		api.WriteError(w, r, http.StatusBadRequest, api.CodeBadRequest, "Idempotency-Key header is required")
		return
	}
	var payload placeTableBetPayload
	if !decodeTableGameJSON(w, r, &payload) {
		return
	}
	if payload.StakeMinor <= 0 {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "stake_minor must be positive")
		return
	}
	roundID := r.PathValue("round_id")
	round, err := h.deps.Rounds.GetRound(r.Context(), identity.TenantID, roundID)
	if err != nil {
		writeTableGameError(w, r, err)
		return
	}
	if err := h.validateFamily(round.GameID); err != nil {
		writeTableGameError(w, r, err)
		return
	}
	betID, err := h.deps.Rounds.PlaceBet(r.Context(), h.deps.Ledger, identity.TenantID, roundID, tablegame.BetRequest{
		UserID: identity.UserID, Selection: payload.Selection, StakeMinor: payload.StakeMinor, IdempotencyKey: idempotencyKey,
	})
	if err != nil {
		writeTableGameError(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusCreated, map[string]any{
		"bet_id": betID, "round_id": roundID, "status": "accepted",
		"selection": payload.Selection, "stake_minor": payload.StakeMinor,
	})
}

func (h *tableGameHandler) result(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.identity(w, r)
	if !ok {
		return
	}
	roundID := r.PathValue("round_id")
	round, err := h.deps.Rounds.GetRound(r.Context(), identity.TenantID, roundID)
	if err != nil {
		writeTableGameError(w, r, err)
		return
	}
	if err := h.validateFamily(round.GameID); err != nil {
		writeTableGameError(w, r, err)
		return
	}
	committed, err := h.deps.Draws.GetDraw(r.Context(), identity.TenantID, roundID)
	if err != nil {
		writeTableGameError(w, r, err)
		return
	}
	now := h.deps.Now().UTC()
	if now.Before(round.LockAt) || now.Before(committed.BettingClosesAt) || now.Before(committed.DrawAt) {
		api.WriteData(w, r, http.StatusOK, map[string]any{
			"commitment": committed.Commitment,
			"status":     round.Status,
		})
		return
	}

	if round.Result == nil {
		if _, err := h.deps.Draws.CloseBetting(r.Context(), identity.TenantID, roundID); err != nil {
			writeTableGameError(w, r, err)
			return
		}
		revealed, err := h.deps.Draws.Reveal(r.Context(), identity.TenantID, roundID)
		if err != nil {
			writeTableGameError(w, r, err)
			return
		}
		var generated tablegame.Draw
		if err := json.Unmarshal([]byte(revealed.Result), &generated); err != nil {
			writeTableGameError(w, r, err)
			return
		}
		if _, err := h.deps.Rounds.LockRound(r.Context(), identity.TenantID, roundID); err != nil && !errors.Is(err, tablegame.ErrInvalidRoundState) {
			writeTableGameError(w, r, err)
			return
		}
		_, sealErr := h.deps.Rounds.SealPreparedDraw(r.Context(), identity.TenantID, roundID, generated)
		if sealErr != nil && !errors.Is(sealErr, tablegame.ErrResultImmutable) {
			writeTableGameError(w, r, sealErr)
			return
		}
		round, err = h.deps.Rounds.GetRound(r.Context(), identity.TenantID, roundID)
		if err != nil {
			writeTableGameError(w, r, err)
			return
		}
	}
	if round.Status != tablegame.StatusSettled {
		if _, err := h.deps.Rounds.SettleRound(r.Context(), h.deps.Ledger, identity.TenantID, roundID); err != nil {
			writeTableGameError(w, r, err)
			return
		}
		round, err = h.deps.Rounds.GetRound(r.Context(), identity.TenantID, roundID)
		if err != nil {
			writeTableGameError(w, r, err)
			return
		}
	}
	api.WriteData(w, r, http.StatusOK, tableRoundData(round, committed.Commitment, true))
}

func (h *tableGameHandler) road(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.identity(w, r)
	if !ok {
		return
	}
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			api.WriteError(w, r, http.StatusBadRequest, api.CodeValidationFailed, "limit must be a positive integer")
			return
		}
		limit = parsed
	}
	road, err := h.deps.Rounds.GetRoad(r.Context(), identity.TenantID, r.PathValue("table_id"), limit)
	if err != nil {
		writeTableGameError(w, r, err)
		return
	}
	if road.Game != h.family {
		writeTableGameError(w, r, errTableGameFamily)
		return
	}
	api.WriteData(w, r, http.StatusOK, road)
}

type tableVaultPreviewPayload struct {
	Reason   string `json:"reason"`
	Password string `json:"password"`
}

func (h *tableGameHandler) preview(w http.ResponseWriter, r *http.Request) {
	actor, tenantID, ok := h.adminIdentity(w, r)
	if !ok {
		return
	}
	roundID := r.PathValue("round_id")
	round, err := h.deps.Rounds.GetRound(r.Context(), tenantID, roundID)
	if err != nil {
		writeTableGameError(w, r, err)
		return
	}
	if err := h.validateFamily(round.GameID); err != nil {
		writeTableGameError(w, r, err)
		return
	}
	var payload tableVaultPreviewPayload
	if !decodeTableGameJSON(w, r, &payload) {
		return
	}
	preview, err := h.deps.Vault.Preview(r.Context(), draw.VaultRequest{
		Actor: actor, TenantID: tenantID, DrawID: roundID,
		IP: r.RemoteAddr, Reason: payload.Reason, Password: payload.Password,
	})
	if err != nil {
		writeTableGameError(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, preview)
}

func tableRoundData(round tablegame.Round, commitment string, includeResult bool) map[string]any {
	data := map[string]any{
		"id": round.ID, "tenant_id": round.TenantID, "table_id": round.TableID,
		"game_id": round.GameID, "round_no": round.RoundNo, "status": round.Status,
		"opened_at": round.OpenedAt.UTC(), "lock_at": round.LockAt.UTC(),
		"draw_at": round.DrawAt, "sealed_at": round.SealedAt,
		"settled_at": round.SettledAt, "commitment": commitment,
	}
	if includeResult && round.Result != nil {
		data["result"] = round.Result
	}
	return data
}

func decodeTableGameJSON(w http.ResponseWriter, r *http.Request, target any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, int64(maxTableGameBody)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		api.WriteError(w, r, http.StatusBadRequest, api.CodeBadRequest, "invalid JSON body")
		return false
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		api.WriteError(w, r, http.StatusBadRequest, api.CodeBadRequest, "invalid JSON body")
		return false
	}
	return true
}

func writeTableGameError(w http.ResponseWriter, r *http.Request, err error) {
	// Responsible-gambling rejections carry their own status, code and neutral
	// message; the generic fallback below would hide them behind a 500.
	if writeResponsibleViolation(w, r, err) {
		return
	}
	switch {
	case errors.Is(err, draw.ErrVaultPassword):
		api.WriteError(w, r, http.StatusUnauthorized, api.CodeUnauthenticated, "invalid vault password")
	case errors.Is(err, draw.ErrVaultLocked):
		api.WriteError(w, r, http.StatusTooManyRequests, api.CodeRateLimited, "vault temporarily locked")
	case errors.Is(err, draw.ErrVaultNotConfigured):
		api.WriteError(w, r, http.StatusServiceUnavailable, api.CodeUnavailable, "draw vault is not configured")
	case errors.Is(err, tablegame.ErrGameCatalogNotConfigured):
		api.WriteError(w, r, http.StatusServiceUnavailable, api.CodeUnavailable, "game catalog is not configured")
	case errors.Is(err, gamecatalog.ErrNotFound), errors.Is(err, gamecatalog.ErrHidden),
		errors.Is(err, gamecatalog.ErrNotAccepting), errors.Is(err, gamecatalog.ErrInvalidTenant):
		writeCatalogError(w, r, err)
	case errors.Is(err, tablegame.ErrRoundNotFound), errors.Is(err, pgx.ErrNoRows):
		api.WriteError(w, r, http.StatusNotFound, api.CodeNotFound, "round not found")
	case errors.Is(err, tablegame.ErrBetClosed), errors.Is(err, tablegame.ErrInvalidRoundState), errors.Is(err, tablegame.ErrResultImmutable), errors.Is(err, draw.ErrInvalidTransition):
		api.WriteError(w, r, http.StatusConflict, api.CodeConflict, "round is not in a valid state")
	case errors.Is(err, tablegame.ErrUnsupportedGame), errors.Is(err, tablegame.ErrInvalidSelection),
		errors.Is(err, errTableGameFamily), errors.Is(err, draw.ErrInvalidInput):
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "invalid table-game request")
	default:
		message := err.Error()
		switch {
		case strings.Contains(message, "table not found"):
			api.WriteError(w, r, http.StatusNotFound, api.CodeNotFound, "table not found")
		case strings.Contains(message, "does not match table"):
			api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "game_id does not match table configuration")
		case strings.Contains(message, "insufficient balance"), strings.Contains(message, "stake"):
			api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "invalid stake or insufficient balance")
		case strings.Contains(message, "idempotency"):
			api.WriteError(w, r, http.StatusConflict, api.CodeConflict, "idempotency key was reused with a different request")
		case strings.Contains(message, "duplicate key"):
			api.WriteError(w, r, http.StatusConflict, api.CodeConflict, "round already exists")
		default:
			api.WriteError(w, r, http.StatusInternalServerError, api.CodeInternal, "internal error")
		}
	}
}
