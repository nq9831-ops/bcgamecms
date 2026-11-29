package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"bcgame/internal/api"
	"bcgame/internal/gamecatalog"
)

func (s *Server) handleBanners(w http.ResponseWriter, r *http.Request) {
	items, err := s.lobby.ListBanners(r.Context(), s.cfg.DefaultTenant, time.Now().UTC())
	if err != nil {
		s.respondError(w, r, "list banners", err)
		return
	}
	result := make([]map[string]any, 0, len(items))
	for _, item := range items {
		result = append(result, map[string]any{
			"id": item.ID, "title": item.Title, "image_url": item.ImageURL,
			"link": item.LinkURL, "link_url": item.LinkURL, "sort": item.Sort, "start_at": item.StartAt, "end_at": item.EndAt,
		})
	}
	api.WriteData(w, r, http.StatusOK, result)
}

func (s *Server) handleCategories(w http.ResponseWriter, r *http.Request) {
	items, err := s.lobby.ListCategories(r.Context(), s.cfg.DefaultTenant)
	if err != nil {
		s.respondError(w, r, "list categories", err)
		return
	}
	result := make([]map[string]any, 0, len(items))
	for _, item := range items {
		result = append(result, map[string]any{"id": item.ID, "name": item.Name, "sort": item.Sort})
	}
	api.WriteData(w, r, http.StatusOK, result)
}

func (s *Server) handleGames(w http.ResponseWriter, r *http.Request) {
	page, err := api.ParsePage(r)
	if err != nil {
		api.WriteAPIError(w, r, err)
		return
	}
	query := r.URL.Query()
	result, err := s.gameCatalog.ListVisible(r.Context(), s.publicTenant(r), gamecatalog.Filter{
		CategoryID: query.Get("category_id"), Search: query.Get("search"), Cursor: page.Cursor, Limit: page.Limit,
	})
	if err != nil {
		writeCatalogError(w, r, err)
		return
	}
	api.WritePage(w, r, catalogGameViews(result.Items), result.NextCursor, result.HasMore)
}

func (s *Server) handleRecentGames(w http.ResponseWriter, r *http.Request) {
	page, err := s.gameCatalog.ListVisible(r.Context(), s.publicTenant(r), gamecatalog.Filter{Limit: 10})
	if err != nil {
		writeCatalogError(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, catalogGameViews(page.Items))
}

func (s *Server) handleGame(w http.ResponseWriter, r *http.Request) {
	item, err := s.gameCatalog.GetVisible(r.Context(), s.publicTenant(r), r.PathValue("id"))
	if err != nil {
		writeCatalogError(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, catalogGameViews([]gamecatalog.Game{item})[0])
}

func (s *Server) publicTenant(r *http.Request) string {
	if tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id")); tenantID != "" {
		return tenantID
	}
	return s.cfg.DefaultTenant
}

func catalogGameViews(items []gamecatalog.Game) []map[string]any {
	result := make([]map[string]any, 0, len(items))
	for _, item := range items {
		status, statusCode := catalogGameStatus(item)
		result = append(result, map[string]any{
			"id": item.GameID, "game_id": item.GameID, "name": item.Name, "description": item.Description,
			"cover_url": item.CoverURL, "icon_url": item.IconURL, "hero_url": item.HeroURL,
			"provider": item.Provider, "category": item.Category, "category_id": item.CategoryID,
			"status": status, "status_code": statusCode, "display_enabled": item.DisplayEnabled,
			"accepting_bets": item.AcceptingBets, "rule_version": item.RuleVersion, "asset_key": item.AssetKey,
			"is_hot": item.Popularity >= 500, "is_new": item.IsNew,
			"popularity": item.Popularity, "sort_order": item.SortOrder,
		})
	}
	return result
}

// catalogGameStatus is the single source of the playability signal a client draws
// on screen. ONLINE means every gate internal/gamecatalog.CheckAccepting enforces
// is open, so a card the player can tap never turns into a rejected bet; the
// player lobby already filters non-active and hidden games out server-side, and
// this keeps the admin directory honest about the ones it still lists.
func catalogGameStatus(item gamecatalog.Game) (string, int) {
	if item.Status == gamecatalog.StatusActive && item.DisplayEnabled && item.AcceptingBets {
		return "ONLINE", 1
	}
	return "MAINTENANCE", 2
}

func (s *Server) handleGetTable(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	table, err := s.game.GetTable(r.Context(), identity.TenantID, r.PathValue("id"))
	if err != nil {
		s.respondError(w, r, "get table", err)
		return
	}
	var current Round
	current, err = s.rounds.Current(r.Context(), identity.TenantID, table.ID)
	if err != nil && !errors.Is(err, errNotFound) {
		s.respondError(w, r, "current round", err)
		return
	}
	roundID := ""
	countdown := int64(0)
	if err == nil {
		roundID = current.ID
		if table.Status == 1 && current.Status == 2 {
			countdown = time.Until(current.LockAt).Milliseconds()
			if countdown < 0 {
				countdown = 0
			}
		}
	}
	rounds, _, _, err := s.rounds.List(r.Context(), identity.TenantID, table.ID, "", 50)
	if err != nil {
		s.respondError(w, r, "table roadmap", err)
		return
	}
	tableName := table.Name
	if tableName == "" {
		tableName = table.ID
	}
	gameName := table.GameID
	if game, err := s.lobby.GetGame(r.Context(), identity.TenantID, table.GameID); err == nil {
		gameName = game.Name
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{
		"id": table.ID, "game_id": table.GameID, "name": tableName, "game_name": gameName, "status": tableStatusText(table.Status),
		"round_id": roundID, "countdown_ms": countdown, "currency": table.Currency,
		"limits": map[string]any{
			"min": wireMoney(table.MinBetMinor, table.Currency),
			"max": wireMoney(table.MaxBetMinor, table.Currency),
		},
		"odds": tableOdds(table.OddsConfig), "roadmap": tableRoadmap(rounds),
		"min_bet_minor": table.MinBetMinor, "max_bet_minor": table.MaxBetMinor,
		"status_code": table.Status, "odds_config": table.OddsConfig,
	})
}

func tableStatusText(status int16) string {
	switch status {
	case 1:
		return "OPEN"
	case 2:
		return "LOCKED"
	default:
		return "MAINTENANCE"
	}
}

func tableOdds(config json.RawMessage) map[string]string {
	odds := map[string]string{
		"banker": "1.95", "player": "2.00", "tie": "8.00", "bankerPair": "3.50", "playerPair": "3.50",
	}
	var configured map[string]string
	if json.Unmarshal(config, &configured) != nil {
		return odds
	}
	for key, value := range configured {
		market := normalizeBetMarket(key)
		if _, ok := odds[market]; ok && value != "" {
			odds[market] = value
		}
	}
	return odds
}

func tableRoadmap(rounds []Round) []map[string]any {
	result := make([]map[string]any, 0, len(rounds))
	for _, round := range rounds {
		if round.Status != 6 || round.ResultCode == nil {
			continue
		}
		var outcome string
		switch strings.ToUpper(strings.TrimSpace(*round.ResultCode)) {
		case "B", "BANKER", "庄":
			outcome = "banker"
		case "P", "PLAYER", "闲":
			outcome = "player"
		case "T", "TIE", "和":
			outcome = "tie"
		default:
			continue
		}
		at := round.OpenedAt
		if round.DrawAt != nil {
			at = *round.DrawAt
		}
		if round.SettledAt != nil {
			at = *round.SettledAt
		}
		result = append(result, map[string]any{"round_id": round.ID, "result": outcome, "at": at.UTC()})
	}
	return result
}
