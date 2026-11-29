package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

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
	api.WritePage(w, r, items, next, hasMore)
}

func parseBetStatusQuery(w http.ResponseWriter, r *http.Request) (int16, string, bool) {
	raw := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("status")))
	switch raw {
	case "":
		return 0, "", true
	case "PENDING":
		return 2, "PENDING", true
	case "WON", "LOST":
		return 4, raw, true
	case "VOID":
		return 0, "VOID", true
	default:
		status, ok := parseStatusQuery(w, r, betStatusText, 6)
		return status, "", ok
	}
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

var dedicatedBetGameIDs = map[string]struct{}{
	"canada28": {}, "aviator": {}, "lucky-racing": {}, "fruit-machine": {}, "mahjong": {},
	"baccarat": {}, "speed-baccarat": {}, "classic-baccarat": {}, "lucky-baccarat": {},
	"dragon-tiger": {}, "dice.sicbo": {}, "sicbo": {}, "dice": {},
}

func requiresDedicatedBetAPI(gameID string) bool {
	_, ok := dedicatedBetGameIDs[strings.ToLower(strings.TrimSpace(gameID))]
	return ok
}

func (s *Server) handleListBets(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	page, err := api.ParsePage(r)
	if err != nil {
		api.WriteAPIError(w, r, err)
		return
	}
	status, wireStatus, ok := parseBetStatusQuery(w, r)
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
	bets := make([]Bet, 0, len(result.Bets))
	for _, bet := range result.Bets {
		bets = append(bets, Bet{
			ID: bet.ID, Status: bet.Status, StakeMinor: bet.TotalStakeMinor,
			PayoutMinor: bet.TotalPayoutMinor, NetWinMinor: bet.NetWinMinor, Currency: bet.Currency,
			RoundID: bet.RoundID, GameID: bet.GameID, TableID: bet.TableID,
			OddsSnapshot: string(bet.OddsSnapshot), PlacedAt: bet.PlacedAt, SettledAt: bet.SettledAt,
		})
	}
	if err := s.bets.Enrich(r.Context(), identity.TenantID, bets); err != nil {
		s.respondError(w, r, "enrich bets", err)
		return
	}
	items := make([]map[string]any, 0, len(bets))
	for _, bet := range bets {
		if wireStatus != "" && wireBetStatus(bet) != wireStatus {
			continue
		}
		items = append(items, betJSON(bet))
	}
	api.WritePage(w, r, items, result.NextCursor, result.NextCursor != "")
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
	// Dedicated services own selection validation and immutable odds snapshots.
	// Keep game.Store reusable internally, but never accept client-supplied
	// snapshots for their games through the generic betting transport.
	if requiresDedicatedBetAPI(payload.GameID) {
		api.WriteError(w, r, http.StatusConflict, "GAME_REQUIRES_DEDICATED_API", "game requires its dedicated betting API")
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
	if err := s.gameCatalog.CheckAccepting(r.Context(), s.gameCatalog, identity.TenantID, payload.GameID); err != nil {
		writeCatalogError(w, r, err)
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
	payout := int64(0)
	if bet.PayoutMinor != nil {
		payout = *bet.PayoutMinor
	}
	market := ""
	if strings.TrimSpace(bet.Market) != "" {
		market = normalizeBetMarket(bet.Market)
	} else {
		market = betSnapshotMarket(bet.OddsSnapshot)
	}
	if market == "" {
		market = "banker"
	}
	odds := bet.Odds
	if odds == "" {
		odds = betSnapshotOdds(bet.OddsSnapshot, market)
	}
	tableName := bet.TableName
	if tableName == "" {
		tableName = bet.TableID
	}
	gameName := bet.GameID
	if gameName == "" {
		gameName = bet.ID
	}
	var settledAt *time.Time
	if bet.SettledAt != nil {
		at := bet.SettledAt.UTC()
		settledAt = &at
	}
	body := map[string]any{
		"id": bet.ID, "table_id": bet.TableID, "table_name": tableName, "game_name": gameName,
		"round_id": bet.RoundID, "market": market, "odds": odds,
		"stake": wireMoney(bet.StakeMinor, bet.Currency), "payout": wireMoney(payout, bet.Currency),
		"status": wireBetStatus(bet), "created_at": bet.PlacedAt.UTC(), "settled_at": settledAt,
		"status_code": bet.Status, "status_text": statusText(betStatusText, bet.Status),
		"settled": bet.SettledAt != nil, "total_stake": wireMoney(bet.StakeMinor, bet.Currency),
		"game_id": bet.GameID, "placed_at": bet.PlacedAt.UTC(),
	}
	if bet.PayoutMinor != nil {
		body["total_payout"] = wireMoney(payout, bet.Currency)
	}
	if bet.NetWinMinor != nil {
		body["net_win_minor"] = *bet.NetWinMinor
	}
	return body
}

func wireBetStatus(bet Bet) string {
	switch bet.Status {
	case 1, 2:
		return "PENDING"
	case 3, 5, 6:
		return "VOID"
	case 4:
		if bet.Settlement != nil {
			if bet.Settlement.Win {
				return "WON"
			}
			return "LOST"
		}
		if bet.PayoutMinor != nil && *bet.PayoutMinor > 0 {
			return "WON"
		}
		return "LOST"
	default:
		return "PENDING"
	}
}

func normalizeBetMarket(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if index := strings.LastIndex(value, "."); index >= 0 {
		value = value[index+1:]
	}
	value = strings.NewReplacer("_", "", "-", "", " ", "").Replace(value)
	switch value {
	case "player":
		return "player"
	case "tie":
		return "tie"
	case "bankerpair", "bankpair":
		return "bankerPair"
	case "playerpair", "playpair":
		return "playerPair"
	default:
		return "banker"
	}
}

func betSnapshotMarket(snapshot string) string {
	var values map[string]string
	if json.Unmarshal([]byte(snapshot), &values) != nil {
		return ""
	}
	for _, key := range []string{"selection", "market", "bet_type"} {
		if value := values[key]; value != "" {
			return normalizeBetMarket(value)
		}
	}
	for key := range values {
		if key != "odds" && strings.Contains(key, ".") {
			return normalizeBetMarket(key)
		}
	}
	return ""
}

func betSnapshotOdds(snapshot, market string) string {
	var values map[string]string
	if json.Unmarshal([]byte(snapshot), &values) != nil {
		return "0"
	}
	if odds := values["odds"]; odds != "" {
		return odds
	}
	for key, odds := range values {
		if normalizeBetMarket(key) == market {
			return odds
		}
	}
	return "0"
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
