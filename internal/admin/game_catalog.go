package admin

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"bcgame/internal/gamecatalog"
)

func (s *Store) handleListGames(w http.ResponseWriter, r *http.Request) {
	tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if tenantID == "" {
		writeAdminError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	items, err := s.gameCatalog.List(r.Context(), tenantID)
	if err != nil {
		writeGameCatalogError(w, r, err)
		return
	}
	writeList(w, items, "")
}

func (s *Store) handleSetGameDisplay(w http.ResponseWriter, r *http.Request) {
	var request struct {
		TenantID string `json:"tenant_id"`
		Enabled  *bool  `json:"enabled"`
	}
	if !decodeGameCatalogSwitch(w, r, &request) {
		return
	}
	if request.Enabled == nil {
		writeAdminError(w, r, http.StatusUnprocessableEntity, "INVALID_REQUEST", "enabled is required")
		return
	}
	item, err := s.gameCatalog.SetDisplay(r.Context(), request.TenantID, r.PathValue("id"), *request.Enabled, adminActor(r))
	if err != nil {
		writeGameCatalogError(w, r, err)
		return
	}
	writeAdminJSON(w, http.StatusOK, item)
}

func (s *Store) handleSetGameAccepting(w http.ResponseWriter, r *http.Request) {
	var request struct {
		TenantID  string `json:"tenant_id"`
		Accepting *bool  `json:"accepting"`
	}
	if !decodeGameCatalogSwitch(w, r, &request) {
		return
	}
	if request.Accepting == nil {
		writeAdminError(w, r, http.StatusUnprocessableEntity, "INVALID_REQUEST", "accepting is required")
		return
	}
	item, err := s.gameCatalog.SetAccepting(r.Context(), request.TenantID, r.PathValue("id"), *request.Accepting, adminActor(r))
	if err != nil {
		writeGameCatalogError(w, r, err)
		return
	}
	writeAdminJSON(w, http.StatusOK, item)
}

func decodeGameCatalogSwitch(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		writeAdminError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "body must be a JSON object")
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		writeAdminError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "body must contain one JSON object")
		return false
	}
	return true
}

func writeGameCatalogError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, gamecatalog.ErrNotFound):
		writeAdminError(w, r, http.StatusNotFound, "GAME_NOT_FOUND", "game not found")
	case errors.Is(err, gamecatalog.ErrHidden):
		writeAdminError(w, r, http.StatusConflict, "GAME_NOT_ACCEPTING", "game is hidden or inactive")
	case errors.Is(err, gamecatalog.ErrNotAccepting):
		writeAdminError(w, r, http.StatusConflict, "GAME_NOT_ACCEPTING", "game is not accepting bets")
	case errors.Is(err, gamecatalog.ErrInvalidTenant):
		writeAdminError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
	default:
		writeAdminError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to update game catalog")
	}
}

func writeAdminJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
