package gateway

import (
	"errors"
	"net/http"
	"strconv"

	"bcgame/internal/api"
	"bcgame/internal/game"
)

var roundStatusText = map[int16]string{
	1: "SCHEDULED",
	2: "OPEN",
	3: "LOCKED",
	4: "DRAWING",
	5: "SETTLING",
	6: "SETTLED",
	7: "CANCELLED",
	8: "VOIDED",
}

var betStatusText = map[int16]string{
	1: "PENDING",
	2: "ACCEPTED",
	3: "REJECTED",
	4: "SETTLED",
	5: "CANCELLED",
	6: "REVERSED",
}

var withdrawalStatusTextMap = map[int16]string{
	1: "PENDING",
	2: "REVIEWING",
	3: "APPROVED",
	4: "PAYING",
	5: "SUCCESS",
	6: "FAILED",
	7: "REFUNDED",
	8: "REJECTED",
	9: "CANCELLED",
}

func statusText(m map[int16]string, status int16) string {
	if text, ok := m[status]; ok {
		return text
	}
	return "UNKNOWN"
}

func withdrawalStatusText(status int16) string {
	return statusText(withdrawalStatusTextMap, status)
}

func roundJSON(round Round) map[string]any {
	return map[string]any{
		"id":          round.ID,
		"table_id":    round.TableID,
		"round_no":    round.RoundNo,
		"status":      round.Status,
		"status_text": statusText(roundStatusText, round.Status),
		"opened_at":   round.OpenedAt.UTC(),
		"lock_at":     round.LockAt.UTC(),
		"draw_at":     round.DrawAt,
		"settled_at":  round.SettledAt,
		"result_code": round.ResultCode,
	}
}

func (s *Server) handleCurrentRound(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	round, err := s.rounds.Current(r.Context(), identity.TenantID, r.PathValue("id"))
	if err != nil {
		s.respondError(w, r, "current round", err)
		return
	}
	api.WriteData(w, r, http.StatusOK, roundJSON(round))
}

func (s *Server) handleRounds(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	page, err := api.ParsePage(r)
	if err != nil {
		api.WriteAPIError(w, r, err)
		return
	}
	rounds, next, hasMore, err := s.rounds.List(r.Context(), identity.TenantID, r.PathValue("id"), page.Cursor, page.Limit)
	if err != nil {
		if errors.Is(err, errInvalidCursor) {
			api.WriteError(w, r, http.StatusBadRequest, api.CodeValidationFailed, "invalid cursor")
			return
		}
		s.respondError(w, r, "list rounds", err)
		return
	}
	items := make([]map[string]any, 0, len(rounds))
	for _, round := range rounds {
		items = append(items, roundJSON(round))
	}
	api.WritePage(w, r, map[string]any{"rounds": items}, next, hasMore)
}

type placeBetPayload struct {
	RoundID     string `json:"round_id"`
	GameID      string `json:"game_id"`
	TableID     string `json:"table_id"`
	BetType     string `json:"bet_type"`
	Selection   string `json:"selection"`
	AmountMinor int64  `json:"amount_minor"`
	Currency    string `json:"currency"`
	Odds        string `json:"odds"`
}

func (s *Server) handleListBets(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	page, err := api.ParsePage(r)
	if err != nil {
		api.WriteAPIError(w, r, err)
		return
	}
	status, ok := parseStatusQuery(w, r, betStatusText, 6)
	if !ok {
		return
	}
	from, ok := parseCreatedFrom(w, r)
	if !ok {
		return
	}
	result, err := s.game.ListBets(r.Context(), identity.TenantID, game.BetFilter{
		UserID: identity.UserID, Status: status, From: from, Cursor: page.Cursor, Limit: page.Limit,
	})
	if err != nil {
		s.respondError(w, r, "list bets", err)
		return
	}
	items := make([]map[string]any, 0, len(result.Bets))
	for _, bet := range result.Bets {
		items = append(items, betJSON(Bet{
			ID: bet.ID, Status: bet.Status, StakeMinor: bet.TotalStakeMinor,
			PayoutMinor: bet.TotalPayoutMinor, NetWinMinor: bet.NetWinMinor, Currency: bet.Currency,
			RoundID: bet.RoundID, GameID: bet.GameID, TableID: bet.TableID,
			PlacedAt: bet.PlacedAt, SettledAt: bet.SettledAt,
		}))
	}
	api.WritePage(w, r, map[string]any{"bets": items}, result.NextCursor, result.NextCursor != "")
}

func (s *Server) handlePlaceBet(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	idempotencyKey := r.Header.Get("Idempotency-Key")
	if idempotencyKey == "" {
		api.WriteError(w, r, http.StatusBadRequest, api.CodeBadRequest, "Idempotency-Key header is required")
		return
	}
	var payload placeBetPayload
	if err := decodeJSON(w, r, &payload); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	if payload.RoundID == "" || payload.GameID == "" || payload.TableID == "" ||
		payload.BetType == "" || payload.Selection == "" || payload.Currency == "" || payload.Odds == "" {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed,
			"round_id, game_id, table_id, bet_type, selection, currency and odds are required")
		return
	}
	if payload.AmountMinor <= 0 {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "amount_minor must be positive")
		return
	}
	if odds, err := strconv.ParseFloat(payload.Odds, 64); err != nil || odds <= 0 {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "odds must be a positive decimal")
		return
	}
	betID, err := s.game.PlaceBet(r.Context(), s.ledger, identity.TenantID, identity.UserID,
		payload.RoundID, payload.GameID, payload.TableID, payload.Currency,
		payload.AmountMinor, payload.Odds, payload.BetType, payload.Selection, idempotencyKey)
	if err != nil {
		s.respondError(w, r, "place bet", err)
		return
	}
	api.WriteData(w, r, http.StatusCreated, map[string]any{
		"bet_id":      betID,
		"status":      statusText(betStatusText, 2),
		"status_text": statusText(betStatusText, 2),
		"total_stake": map[string]any{
			"amount_minor": payload.AmountMinor,
			"currency":     payload.Currency,
		},
	})
}

func betJSON(bet Bet) map[string]any {
	body := map[string]any{
		"id":          bet.ID,
		"status":      bet.Status,
		"status_text": statusText(betStatusText, bet.Status),
		"settled":     bet.Settlement != nil,
		"total_stake": map[string]any{
			"amount_minor": bet.StakeMinor,
			"currency":     bet.Currency,
		},
		"round_id":   bet.RoundID,
		"game_id":    bet.GameID,
		"table_id":   bet.TableID,
		"placed_at":  bet.PlacedAt.UTC(),
		"settled_at": bet.SettledAt,
	}
	if bet.PayoutMinor != nil {
		body["total_payout"] = map[string]any{"amount_minor": *bet.PayoutMinor, "currency": bet.Currency}
	}
	if bet.NetWinMinor != nil {
		body["net_win_minor"] = *bet.NetWinMinor
	}
	return body
}

func (s *Server) handleGetBet(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	bet, err := s.bets.Get(r.Context(), identity.TenantID, identity.UserID, r.PathValue("id"))
	if err != nil {
		s.respondError(w, r, "get bet", err)
		return
	}
	api.WriteData(w, r, http.StatusOK, betJSON(bet))
}

func (s *Server) handleGetSettlement(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	bet, err := s.bets.Get(r.Context(), identity.TenantID, identity.UserID, r.PathValue("id"))
	if err != nil {
		s.respondError(w, r, "get settlement", err)
		return
	}
	if bet.Settlement == nil {
		api.WriteError(w, r, http.StatusNotFound, api.CodeNotFound, "settlement not found")
		return
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{
		"bet_id":  bet.ID,
		"settled": true,
		"win":     bet.Settlement.Win,
		"payout": map[string]any{
			"amount_minor": bet.Settlement.PayoutMinor,
			"currency":     bet.Currency,
		},
	})
}
