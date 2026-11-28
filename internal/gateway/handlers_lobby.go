package gateway

import (
	"net/http"
	"time"

	"bcgame/internal/api"
	"bcgame/internal/lobby"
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
	result, err := s.lobby.ListGames(r.Context(), s.cfg.DefaultTenant, lobby.GameFilter{
		CategoryID: query.Get("category_id"), Search: query.Get("search"), Cursor: page.Cursor, Limit: page.Limit,
	})
	if err != nil {
		s.respondError(w, r, "list games", err)
		return
	}
	api.WritePage(w, r, gameViews(result.Items), result.NextCursor, result.HasMore)
}

func (s *Server) handleRecentGames(w http.ResponseWriter, r *http.Request) {
	// The lobby domain currently exposes only its popularity-ordered catalog.
	// Keep the route useful without reading domain tables directly; a true
	// per-user recent list requires a lobby.Store.ListRecentGames contract.
	page, err := s.lobby.ListGames(r.Context(), s.cfg.DefaultTenant, lobby.GameFilter{Limit: 10})
	if err != nil {
		s.respondError(w, r, "list recent games", err)
		return
	}
	api.WriteData(w, r, http.StatusOK, gameViews(page.Items))
}

func (s *Server) handleGame(w http.ResponseWriter, r *http.Request) {
	item, err := s.lobby.GetGame(r.Context(), s.cfg.DefaultTenant, r.PathValue("id"))
	if err != nil {
		s.respondError(w, r, "get game", err)
		return
	}
	api.WriteData(w, r, http.StatusOK, gameViews([]lobby.Game{item})[0])
}

func gameViews(items []lobby.Game) []map[string]any {
	result := make([]map[string]any, 0, len(items))
	for _, item := range items {
		result = append(result, map[string]any{
			"id": item.ID, "name": item.Name, "description": item.Description,
			"cover_url": item.CoverURL, "provider": item.Provider, "category_id": item.CategoryID,
			"status": gameStatusText(item.Status), "is_hot": item.Popularity >= 500, "is_new": false,
			"status_code": item.Status, "popularity": item.Popularity,
		})
	}
	return result
}

func gameStatusText(status int16) string {
	if status == 1 {
		return "ONLINE"
	}
	return "MAINTENANCE"
}

func (s *Server) handleGetTable(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	table, err := s.game.GetTable(r.Context(), identity.TenantID, r.PathValue("id"))
	if err != nil {
		s.respondError(w, r, "get table", err)
		return
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{
		"id": table.ID, "game_id": table.GameID, "currency": table.Currency,
		"min_bet_minor": table.MinBetMinor, "max_bet_minor": table.MaxBetMinor,
		"status": table.Status, "odds_config": table.OddsConfig,
	})
}
