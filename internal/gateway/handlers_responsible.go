package gateway

import (
	"net/http"
	"strings"

	"bcgame/internal/api"
)

// rgCurrency resolves the currency a responsible-gambling read is scoped to.
// The optional ?currency= query wins; otherwise the player profile currency is
// used, so a client that never sends the parameter still sees its own wallet.
func (s *Server) rgCurrency(r *http.Request, profile User) string {
	if currency := strings.TrimSpace(r.URL.Query().Get("currency")); currency != "" {
		return currency
	}
	return profile.Currency
}

// handleRGStatus returns the player's restrictions, effective and pending
// limits, usage, unacknowledged reminders, marketing flag and the help
// resources of the profile country.
func (s *Server) handleRGStatus(w http.ResponseWriter, r *http.Request) {
	if s.responsible == nil {
		http.NotFound(w, r)
		return
	}
	identity, _ := api.IdentityFromContext(r.Context())
	profile, err := s.users.Get(r.Context(), identity.UserID)
	if err != nil {
		s.respondError(w, r, "rg profile", err)
		return
	}
	status, err := s.responsible.Status(r.Context(), identity.TenantID, identity.UserID,
		s.rgCurrency(r, profile), profile.Country)
	if err != nil {
		s.respondError(w, r, "rg status", err)
		return
	}
	api.WriteData(w, r, http.StatusOK, status)
}

// handleRGStats returns the day, week and month deposit/wager/net/loss totals of
// one currency.
func (s *Server) handleRGStats(w http.ResponseWriter, r *http.Request) {
	if s.responsible == nil {
		http.NotFound(w, r)
		return
	}
	identity, _ := api.IdentityFromContext(r.Context())
	profile, err := s.users.Get(r.Context(), identity.UserID)
	if err != nil {
		s.respondError(w, r, "rg profile", err)
		return
	}
	stats, err := s.responsible.Stats(r.Context(), identity.TenantID, identity.UserID,
		s.rgCurrency(r, profile))
	if err != nil {
		s.respondError(w, r, "rg stats", err)
		return
	}
	api.WriteData(w, r, http.StatusOK, stats)
}
