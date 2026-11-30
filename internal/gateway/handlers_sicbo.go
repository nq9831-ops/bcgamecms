package gateway

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"bcgame/internal/admin"
	"bcgame/internal/api"
	"bcgame/internal/draw"
	"bcgame/internal/tablegame"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/oklog/ulid/v2"
)

// SicBoDependencies contains the shared table-game and W43 draw-vault stores.
// Pool ownership remains with the caller.
type SicBoDependencies struct {
	Tables *tablegame.Store
	Draws  *draw.Store
	Vault  *draw.Vault
	Admin  *admin.Store
}

type sicBoHandler struct {
	server  *Server
	tables  *tablegame.Store
	draws   *draw.Store
	vault   *draw.Vault
	admin   *admin.Store
	engine  tablegame.RuleEngine
	roundMu sync.Mutex
}

// RegisterSicBoRoutes registers the authenticated Sic Bo API on mux. It is
// intentionally explicit so deployments can opt in without changing the base
// gateway server or command wiring.
func RegisterSicBoRoutes(server *Server, mux *http.ServeMux, dependencies SicBoDependencies) error {
	if server == nil || mux == nil {
		return errors.New("gateway: server and mux are required")
	}
	if dependencies.Tables == nil || dependencies.Draws == nil || dependencies.Admin == nil {
		return errors.New("gateway: Sic Bo tablegame, draw and admin stores are required")
	}
	engine, err := tablegame.NewEngine(tablegame.GameSicBo)
	if err != nil {
		return err
	}
	tablegame.WithGameCatalog(server.gameCatalog)(dependencies.Tables)
	handler := &sicBoHandler{
		server: server,
		tables: dependencies.Tables,
		draws:  dependencies.Draws,
		vault:  dependencies.Vault,
		admin:  dependencies.Admin,
		engine: engine,
	}

	server.private(mux, http.MethodPost, "/v1/sicbo/rounds", handler.createRound)
	server.private(mux, http.MethodGet, "/v1/sicbo/rounds/current", handler.currentRound)
	server.private(mux, http.MethodPost, "/v1/sicbo/bets", handler.placeBet)
	server.private(mux, http.MethodGet, "/v1/sicbo/results/{round_id}", handler.result)
	server.private(mux, http.MethodGet, "/v1/sicbo/road", handler.road)
	mux.Handle(http.MethodPost+" /v1/admin/draws/{draw_id}/vault-preview", admin.Authenticate(
		server.cfg.AdminToken, server.cfg.AdminActor,
		dependencies.Admin.Authorize("reports.view")(server.limiter.Middleware(http.HandlerFunc(handler.vaultPreview)))))
	return nil
}

func (h *sicBoHandler) createRound(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	var payload struct {
		TableID string `json:"table_id"`
		GameID  string `json:"game_id"`
		RoundNo int64  `json:"round_no"`
	}
	if err := decodeJSON(w, r, &payload); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	payload.TableID = strings.TrimSpace(payload.TableID)
	payload.GameID = strings.TrimSpace(payload.GameID)
	if payload.TableID == "" {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "table_id is required")
		return
	}
	if payload.GameID == "" {
		payload.GameID = "sicbo"
	}
	game, err := tablegame.ResolveGame(payload.GameID)
	if err != nil || game != tablegame.GameSicBo {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "game_id must identify Sic Bo")
		return
	}
	if payload.RoundNo < 0 {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "round_no must be positive")
		return
	}
	if payload.RoundNo == 0 {
		payload.RoundNo = time.Now().UTC().UnixNano()
	}

	round, sealed, err := h.createPreparedRound(r.Context(), identity.TenantID, payload.TableID, payload.GameID, payload.RoundNo)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusCreated, h.roundPayload(round, sealed))
}

func (h *sicBoHandler) createPreparedRound(ctx context.Context, tenantID, tableID, gameID string, roundNo int64) (round tablegame.Round, sealed draw.Draw, err error) {
	result, err := h.generateResult()
	if err != nil {
		return round, sealed, err
	}
	now := time.Now().UTC()
	openedAt := now.Add(-time.Second)
	lockAt := now.Add(30 * time.Second)
	drawAt := lockAt.Add(5 * time.Second)
	roundID := ulid.Make().String()
	round, err = h.tables.CreateRound(ctx, tablegame.RoundSpec{
		ID: roundID, TenantID: tenantID, TableID: tableID, GameID: gameID,
		RoundNo: roundNo, OpenedAt: openedAt, LockAt: lockAt, DrawAt: drawAt,
	})
	if err != nil {
		return round, sealed, err
	}
	drawCreated := false
	defer func() {
		if !drawCreated {
			if _, voidErr := h.tables.VoidRound(context.Background(), h.server.ledger, tenantID, roundID); voidErr != nil {
				h.server.logger.Error("gateway: compensate sic-bo round", "round_id", roundID, "err", voidErr)
			}
		}
	}()
	round, err = h.tables.OpenRound(ctx, tenantID, roundID)
	if err != nil {
		return round, sealed, err
	}
	sealed, err = h.draws.CreateDraw(ctx, draw.CreateDrawInput{
		ID: roundID, TenantID: tenantID, GameID: gameID, TableID: tableID,
		PeriodNo: roundNo, RoundNo: roundNo, Result: result,
		BettingOpensAt: openedAt, BettingClosesAt: lockAt, DrawAt: drawAt,
	})
	if err != nil {
		return round, sealed, err
	}
	drawCreated = true
	sealed, err = h.draws.Commit(ctx, tenantID, roundID)
	return round, sealed, err
}

func (h *sicBoHandler) currentRound(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	tableID := strings.TrimSpace(r.URL.Query().Get("table_id"))
	if tableID == "" {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "table_id is required")
		return
	}
	h.roundMu.Lock()
	defer h.roundMu.Unlock()
	sealed, err := h.currentDraw(r.Context(), identity.TenantID, tableID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	sealed, err = h.advanceAndSettle(r.Context(), identity.TenantID, sealed.ID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	if sealed.Status == draw.StatusSettled {
		err := h.tables.WithTableLock(r.Context(), identity.TenantID, tableID, func() error {
			active, activeErr := h.activeDraw(r.Context(), identity.TenantID, tableID)
			if activeErr != nil && !errors.Is(activeErr, tablegame.ErrRoundNotFound) {
				return activeErr
			}
			if activeErr == nil {
				sealed, err = h.advanceAndSettle(r.Context(), identity.TenantID, active.ID)
				return err
			}
			nextRoundNo := sealed.RoundNo + 1
			orphan, orphanErr := h.tables.GetActiveRound(r.Context(), identity.TenantID, tableID)
			if orphanErr != nil && !errors.Is(orphanErr, tablegame.ErrRoundNotFound) {
				return orphanErr
			}
			if orphanErr == nil {
				if _, drawErr := h.draws.GetDraw(r.Context(), identity.TenantID, orphan.ID); errors.Is(drawErr, pgx.ErrNoRows) {
					// A crash between table-round and W43 creation left no committed
					// result to reveal. Refund accepted bets before reopening the table.
					if _, err := h.tables.VoidRound(r.Context(), h.server.ledger, identity.TenantID, orphan.ID); err != nil {
						return err
					}
				} else if drawErr != nil {
					return drawErr
				} else {
					sealed, err = h.advanceAndSettle(r.Context(), identity.TenantID, orphan.ID)
					return err
				}
				if orphan.RoundNo >= nextRoundNo {
					nextRoundNo = orphan.RoundNo + 1
				}
			}
			_, sealed, err = h.createPreparedRound(r.Context(), identity.TenantID, tableID, sealed.GameID, nextRoundNo)
			return err
		})
		if err != nil {
			h.writeError(w, r, err)
			return
		}
	}
	round, err := h.tables.GetRound(r.Context(), identity.TenantID, sealed.ID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, h.roundPayload(round, sealed))
}

func (h *sicBoHandler) placeBet(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	idempotencyKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if idempotencyKey == "" {
		api.WriteError(w, r, http.StatusBadRequest, api.CodeBadRequest, "Idempotency-Key header is required")
		return
	}
	var payload struct {
		RoundID     string `json:"round_id"`
		Selection   string `json:"selection"`
		AmountMinor int64  `json:"amount_minor"`
		StakeMinor  int64  `json:"stake_minor"`
	}
	if err := decodeJSON(w, r, &payload); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	payload.RoundID = strings.TrimSpace(payload.RoundID)
	payload.Selection = strings.TrimSpace(payload.Selection)
	if payload.RoundID == "" || payload.Selection == "" {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "round_id and selection are required")
		return
	}
	if payload.AmountMinor == 0 {
		payload.AmountMinor = payload.StakeMinor
	}
	if payload.AmountMinor <= 0 {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "amount_minor must be positive")
		return
	}
	round, err := h.tables.GetRound(r.Context(), identity.TenantID, payload.RoundID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	game, err := tablegame.ResolveGame(round.GameID)
	if err != nil || game != tablegame.GameSicBo {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "round is not Sic Bo")
		return
	}
	betID, err := h.tables.PlaceBet(r.Context(), h.server.ledger, identity.TenantID, payload.RoundID, tablegame.BetRequest{
		UserID: identity.UserID, Selection: payload.Selection, StakeMinor: payload.AmountMinor, IdempotencyKey: idempotencyKey,
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusCreated, map[string]any{
		"bet_id": betID, "round_id": payload.RoundID, "selection": payload.Selection,
		"status": "ACCEPTED", "total_stake": map[string]any{"amount_minor": payload.AmountMinor, "currency": "CNY"},
	})
}

func (h *sicBoHandler) result(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	roundID := strings.TrimSpace(r.PathValue("round_id"))
	sealed, err := h.draws.GetDraw(r.Context(), identity.TenantID, roundID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	if !h.isSicBo(sealed.GameID) {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "draw is not Sic Bo")
		return
	}
	round, err := h.tables.GetRound(r.Context(), identity.TenantID, roundID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	sealed, err = h.advanceAndSettle(r.Context(), identity.TenantID, roundID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	round, err = h.tables.GetRound(r.Context(), identity.TenantID, roundID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	payload := h.roundPayload(round, sealed)
	if sealed.Status == draw.StatusResultPublished || sealed.Status == draw.StatusSettling || sealed.Status == draw.StatusSettled {
		revealed, err := h.draws.Reveal(r.Context(), identity.TenantID, roundID)
		if err != nil {
			h.writeError(w, r, err)
			return
		}
		payload["result"] = revealed.Result
		payload["server_seed"] = revealed.ServerSeed
		payload["nonce"] = revealed.Nonce
		drawValue, outcome, err := h.decodeResult(revealed.Result)
		if err != nil {
			h.writeError(w, r, err)
			return
		}
		payload["draw"] = drawValue
		payload["outcome"] = outcome
	}
	api.WriteData(w, r, http.StatusOK, payload)
}

func (h *sicBoHandler) road(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	tableID := strings.TrimSpace(r.URL.Query().Get("table_id"))
	if tableID == "" {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "table_id is required")
		return
	}
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			api.WriteError(w, r, http.StatusBadRequest, api.CodeValidationFailed, "limit must be a positive integer")
			return
		}
		limit = parsed
	}
	if limit > 500 {
		limit = 500
	}
	draws, err := h.draws.ListTableDraws(r.Context(), identity.TenantID, tableID, 500)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	points := make([]tablegame.RoadPoint, 0, len(draws))
	for index := len(draws) - 1; index >= 0; index-- {
		item := draws[index]
		if !h.isSicBo(item.GameID) {
			continue
		}
		advanced, err := h.advanceAndSettle(r.Context(), identity.TenantID, item.ID)
		if err != nil {
			h.writeError(w, r, err)
			return
		}
		if advanced.Status != draw.StatusResultPublished && advanced.Status != draw.StatusSettling && advanced.Status != draw.StatusSettled {
			continue
		}
		revealed, err := h.draws.Reveal(r.Context(), identity.TenantID, item.ID)
		if err != nil {
			h.writeError(w, r, err)
			return
		}
		drawValue, _, err := h.decodeResult(revealed.Result)
		if err != nil {
			h.writeError(w, r, err)
			return
		}
		point, err := h.engine.RoadPoint(drawValue, item.ID)
		if err != nil {
			h.writeError(w, r, err)
			return
		}
		points = append(points, point)
	}
	if len(points) > limit {
		points = points[len(points)-limit:]
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{"game": tablegame.GameSicBo, "points": points})
}

func (h *sicBoHandler) vaultPreview(w http.ResponseWriter, r *http.Request) {
	if h.vault == nil {
		api.WriteError(w, r, http.StatusServiceUnavailable, "VAULT_NOT_CONFIGURED", "draw vault is not configured")
		return
	}
	tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if tenantID == "" {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "tenant_id is required")
		return
	}
	roundID := strings.TrimSpace(r.PathValue("draw_id"))
	sealed, err := h.draws.GetDraw(r.Context(), tenantID, roundID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	if !h.isSicBo(sealed.GameID) {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "draw is not Sic Bo")
		return
	}
	var payload struct {
		Password string `json:"password"`
		Reason   string `json:"reason"`
	}
	if err := decodeJSON(w, r, &payload); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	preview, err := h.vault.Preview(r.Context(), draw.VaultRequest{
		Actor: h.server.cfg.AdminActor, TenantID: tenantID, DrawID: roundID,
		IP: r.RemoteAddr, Reason: payload.Reason, Password: payload.Password,
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, preview)
}

func (h *sicBoHandler) generateResult() (string, error) {
	value := tablegame.Draw{}
	for index := range value.Dice {
		number, err := rand.Int(rand.Reader, big.NewInt(6))
		if err != nil {
			return "", fmt.Errorf("gateway: generate Sic Bo die: %w", err)
		}
		value.Dice[index] = int(number.Int64()) + 1
	}
	if _, err := h.engine.Outcome(value); err != nil {
		return "", err
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("gateway: encode Sic Bo result: %w", err)
	}
	return string(encoded), nil
}

func (h *sicBoHandler) decodeResult(result string) (tablegame.Draw, tablegame.Outcome, error) {
	var value tablegame.Draw
	if err := json.Unmarshal([]byte(result), &value); err != nil {
		return tablegame.Draw{}, tablegame.Outcome{}, fmt.Errorf("gateway: decode Sic Bo result: %w", err)
	}
	outcome, err := h.engine.Outcome(value)
	if err != nil {
		return tablegame.Draw{}, tablegame.Outcome{}, err
	}
	return value, outcome, nil
}

func (h *sicBoHandler) currentDraw(ctx context.Context, tenantID, tableID string) (draw.Draw, error) {
	item, err := h.draws.GetCurrentDraw(ctx, tenantID, tableID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !h.isSicBo(item.GameID)) {
		return draw.Draw{}, tablegame.ErrRoundNotFound
	}
	return item, err
}

func (h *sicBoHandler) activeDraw(ctx context.Context, tenantID, tableID string) (draw.Draw, error) {
	item, err := h.draws.GetActiveDraw(ctx, tenantID, tableID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !h.isSicBo(item.GameID)) {
		return draw.Draw{}, tablegame.ErrRoundNotFound
	}
	return item, err
}

func (h *sicBoHandler) advanceDraw(ctx context.Context, tenantID, drawID string) (draw.Draw, error) {
	current, err := h.draws.GetDraw(ctx, tenantID, drawID)
	if err != nil {
		return draw.Draw{}, err
	}
	refresh := func() bool {
		latest, getErr := h.draws.GetDraw(ctx, tenantID, drawID)
		if getErr != nil {
			err = getErr
			return false
		}
		current = latest
		return true
	}
	if current.Status == draw.StatusUpcoming {
		next, transitionErr := h.draws.Commit(ctx, tenantID, drawID)
		switch {
		case transitionErr == nil:
			current = next
		case errors.Is(transitionErr, draw.ErrInvalidTransition):
			if !refresh() {
				return draw.Draw{}, err
			}
		default:
			return draw.Draw{}, transitionErr
		}
	}
	if current.Status == draw.StatusBettingOpen {
		next, transitionErr := h.draws.CloseBetting(ctx, tenantID, drawID)
		switch {
		case transitionErr == nil:
			current = next
		case errors.Is(transitionErr, draw.ErrInvalidTransition):
			if !refresh() {
				return draw.Draw{}, err
			}
		default:
			return draw.Draw{}, transitionErr
		}
	}
	if current.Status == draw.StatusBettingClosed {
		next, transitionErr := h.draws.Reveal(ctx, tenantID, drawID)
		switch {
		case transitionErr == nil:
			current = next.Draw
		case errors.Is(transitionErr, draw.ErrInvalidTransition):
			if !refresh() {
				return draw.Draw{}, err
			}
			if current.Status == draw.StatusBettingClosed {
				// Betting is closed but the committed draw time has not arrived.
				return current, nil
			}
		default:
			return draw.Draw{}, transitionErr
		}
	}
	return current, nil
}

func (h *sicBoHandler) advanceAndSettle(ctx context.Context, tenantID, roundID string) (draw.Draw, error) {
	sealed, err := h.advanceDraw(ctx, tenantID, roundID)
	if err != nil {
		return draw.Draw{}, err
	}
	if err := h.lockClosedRound(ctx, tenantID, roundID, sealed); err != nil {
		return draw.Draw{}, err
	}
	switch sealed.Status {
	case draw.StatusResultPublished, draw.StatusSettling, draw.StatusSettled:
		revealed, err := h.draws.Reveal(ctx, tenantID, roundID)
		if err != nil {
			return draw.Draw{}, err
		}
		var generated tablegame.Draw
		if err := json.Unmarshal([]byte(revealed.Result), &generated); err != nil {
			return draw.Draw{}, err
		}
		if _, err := h.tables.SealPreparedDraw(ctx, tenantID, roundID, generated); err != nil {
			return draw.Draw{}, err
		}
		if _, err := h.tables.SettleRound(ctx, h.server.ledger, tenantID, roundID); err != nil {
			return draw.Draw{}, err
		}
		return h.draws.MarkSettled(ctx, tenantID, roundID)
	default:
		return sealed, nil
	}
}

func (h *sicBoHandler) lockClosedRound(ctx context.Context, tenantID, roundID string, sealed draw.Draw) error {
	switch sealed.Status {
	case draw.StatusBettingClosed, draw.StatusDrawPending, draw.StatusResultPublished, draw.StatusSettling, draw.StatusSettled:
		round, err := h.tables.GetRound(ctx, tenantID, roundID)
		if err != nil {
			return err
		}
		if round.Status == tablegame.StatusOpen {
			_, err = h.tables.LockRound(ctx, tenantID, roundID)
		}
		return err
	default:
		return nil
	}
}

func (h *sicBoHandler) roundPayload(round tablegame.Round, sealed draw.Draw) map[string]any {
	return map[string]any{
		"id": round.ID, "round_id": round.ID, "table_id": round.TableID, "game_id": round.GameID,
		"round_no": round.RoundNo, "status": sealed.Status, "round_status": round.Status,
		"commitment": sealed.Commitment, "betting_opens_at": sealed.BettingOpensAt,
		"betting_closes_at": sealed.BettingClosesAt, "draw_at": sealed.DrawAt,
	}
}

func (h *sicBoHandler) isSicBo(gameID string) bool {
	game, err := tablegame.ResolveGame(gameID)
	return err == nil && game == tablegame.GameSicBo
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func (h *sicBoHandler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	if writeResponsibleViolation(w, r, err) {
		return
	}
	switch {
	case isUniqueViolation(err):
		api.WriteError(w, r, http.StatusConflict, "ROUND_ALREADY_EXISTS", "round already exists")
	case errors.Is(err, tablegame.ErrRoundNotFound), errors.Is(err, pgx.ErrNoRows):
		api.WriteError(w, r, http.StatusNotFound, api.CodeNotFound, "round not found")
	case errors.Is(err, tablegame.ErrInvalidSelection), errors.Is(err, tablegame.ErrInvalidDraw), errors.Is(err, tablegame.ErrUnsupportedGame):
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "invalid Sic Bo selection or result")
	case errors.Is(err, tablegame.ErrBetClosed), errors.Is(err, tablegame.ErrInvalidRoundState), errors.Is(err, draw.ErrInvalidTransition):
		api.WriteError(w, r, http.StatusConflict, "INVALID_SICBO_STATE", "Sic Bo round is not in the required state")
	case errors.Is(err, draw.ErrInvalidInput):
		api.WriteError(w, r, http.StatusBadRequest, api.CodeBadRequest, "invalid draw request")
	case errors.Is(err, draw.ErrVaultPassword):
		api.WriteError(w, r, http.StatusUnauthorized, "VAULT_AUTH_FAILED", "invalid vault password")
	case errors.Is(err, draw.ErrVaultLocked):
		api.WriteError(w, r, http.StatusTooManyRequests, "VAULT_LOCKED", "vault is temporarily locked")
	case errors.Is(err, draw.ErrVaultNotConfigured):
		api.WriteError(w, r, http.StatusServiceUnavailable, "VAULT_NOT_CONFIGURED", "draw vault is not configured")
	default:
		h.server.respondError(w, r, "sic bo", err)
	}
}
