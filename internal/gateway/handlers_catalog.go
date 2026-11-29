package gateway

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"bcgame/internal/api"
	"bcgame/internal/gamecatalog"
)

func writeCatalogError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, gamecatalog.ErrNotFound):
		api.WriteError(w, r, http.StatusNotFound, "GAME_NOT_FOUND", "game not found")
	case errors.Is(err, gamecatalog.ErrHidden):
		api.WriteError(w, r, http.StatusConflict, "GAME_NOT_ACCEPTING", "game is hidden or inactive")
	case errors.Is(err, gamecatalog.ErrNotAccepting):
		api.WriteError(w, r, http.StatusConflict, "GAME_NOT_ACCEPTING", "game is not accepting bets")
	case errors.Is(err, gamecatalog.ErrInvalidTenant):
		api.WriteError(w, r, http.StatusBadRequest, api.CodeValidationFailed, "tenant_id is required")
	case errors.Is(err, gamecatalog.ErrInvalidCursor):
		api.WriteError(w, r, http.StatusBadRequest, api.CodeValidationFailed, "invalid cursor")
	default:
		api.WriteError(w, r, http.StatusInternalServerError, api.CodeInternal, "internal error")
	}
}

func (s *Server) handleAdminListGames(w http.ResponseWriter, r *http.Request) {
	tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if tenantID == "" {
		writeCatalogError(w, r, gamecatalog.ErrInvalidTenant)
		return
	}
	items, err := s.gameCatalog.List(r.Context(), tenantID)
	if err != nil {
		writeCatalogError(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, catalogGameViews(items))
}

func (s *Server) handleAdminSetDisplay(w http.ResponseWriter, r *http.Request) {
	var request struct {
		TenantID string `json:"tenant_id"`
		Enabled  *bool  `json:"enabled"`
	}
	if !decodeCatalogSwitch(w, r, &request) {
		return
	}
	if request.Enabled == nil {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "enabled is required")
		return
	}
	item, err := s.gameCatalog.SetDisplay(r.Context(), request.TenantID, r.PathValue("id"), *request.Enabled, s.cfg.AdminActor)
	if err != nil {
		writeCatalogError(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, catalogGameViews([]gamecatalog.Game{item})[0])
}

func (s *Server) handleAdminSetAccepting(w http.ResponseWriter, r *http.Request) {
	var request struct {
		TenantID  string `json:"tenant_id"`
		Accepting *bool  `json:"accepting"`
	}
	if !decodeCatalogSwitch(w, r, &request) {
		return
	}
	if request.Accepting == nil {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "accepting is required")
		return
	}
	item, err := s.gameCatalog.SetAccepting(r.Context(), request.TenantID, r.PathValue("id"), *request.Accepting, s.cfg.AdminActor)
	if err != nil {
		writeCatalogError(w, r, err)
		return
	}
	api.WriteData(w, r, http.StatusOK, catalogGameViews([]gamecatalog.Game{item})[0])
}

func decodeCatalogSwitch(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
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
