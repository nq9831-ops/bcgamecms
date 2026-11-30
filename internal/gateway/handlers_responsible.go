package gateway

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"bcgame/internal/api"
	"bcgame/internal/responsible"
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

// decodeRGJSON decodes exactly one JSON object and rejects unknown fields, so a
// typo in a responsible-gambling payload cannot silently change its meaning.
func decodeRGJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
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

// handleRGSetLimit records a player limit change. A decrease applies at once; an
// increase or a removal becomes pending and only takes effect after the
// configured delay, which the response reports through pending.
func (s *Server) handleRGSetLimit(w http.ResponseWriter, r *http.Request) {
	if s.responsible == nil {
		http.NotFound(w, r)
		return
	}
	identity, _ := api.IdentityFromContext(r.Context())
	var request struct {
		Currency string `json:"currency"`
		Kind     int16  `json:"kind"`
		Period   int16  `json:"period"`
		Value    *int64 `json:"value"`
	}
	if !decodeRGJSON(w, r, &request) {
		return
	}
	if request.Kind == 0 || request.Period == 0 {
		api.WriteError(w, r, http.StatusBadRequest, "RG_INVALID_REQUEST", "kind and period are required")
		return
	}
	profile, err := s.users.Get(r.Context(), identity.UserID)
	if err != nil {
		s.respondError(w, r, "rg profile", err)
		return
	}
	currency := strings.TrimSpace(request.Currency)
	if currency == "" {
		currency = profile.Currency
	}
	change, pending, err := s.responsible.SetLimit(r.Context(), identity.TenantID, identity.UserID,
		currency, responsible.Kind(request.Kind), responsible.Period(request.Period),
		request.Value, identity.UserID)
	if err != nil {
		s.respondError(w, r, "rg set limit", err)
		return
	}
	// An immediate (or lowered) limit has no pending change row; omitting the
	// field avoids returning a zero-valued change the client could mistake for a
	// real one.
	response := map[string]any{"pending": pending}
	if pending {
		response["change"] = change
	}
	api.WriteData(w, r, http.StatusCreated, response)
}

// handleRGCancelLimitChange cancels a pending limit change owned by the player.
func (s *Server) handleRGCancelLimitChange(w http.ResponseWriter, r *http.Request) {
	if s.responsible == nil {
		http.NotFound(w, r)
		return
	}
	identity, _ := api.IdentityFromContext(r.Context())
	if err := s.responsible.CancelLimitChange(r.Context(), identity.TenantID, identity.UserID,
		r.PathValue("id"), identity.UserID); err != nil {
		s.respondError(w, r, "rg cancel limit change", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// coolingOffDurations maps the public duration enum onto the whitelisted
// windows of responsible.Service.
var coolingOffDurations = map[string]time.Duration{
	"24h": 24 * time.Hour,
	"7d":  7 * 24 * time.Hour,
	"30d": 30 * 24 * time.Hour,
}

// selfExclusionDurations maps the public duration enum; "permanent" is a zero
// duration, which the service stores as a nil ends_at.
var selfExclusionDurations = map[string]time.Duration{
	"6m":        6 * 30 * 24 * time.Hour,
	"1y":        365 * 24 * time.Hour,
	"permanent": 0,
}

// handleRGCoolingOff starts a player cooling-off period.
func (s *Server) handleRGCoolingOff(w http.ResponseWriter, r *http.Request) {
	if s.responsible == nil {
		http.NotFound(w, r)
		return
	}
	identity, _ := api.IdentityFromContext(r.Context())
	var request struct {
		Duration string `json:"duration"`
	}
	if !decodeRGJSON(w, r, &request) {
		return
	}
	duration, ok := coolingOffDurations[strings.TrimSpace(request.Duration)]
	if !ok {
		api.WriteError(w, r, http.StatusUnprocessableEntity, "RG_INVALID_REQUEST",
			"duration must be one of 24h, 7d, 30d")
		return
	}
	restriction, err := s.responsible.StartCoolingOff(r.Context(), identity.TenantID, identity.UserID,
		duration, identity.UserID)
	if err != nil {
		s.respondError(w, r, "rg cooling off", err)
		return
	}
	api.WriteData(w, r, http.StatusCreated, restriction)
}

// handleRGSelfExclusion starts a player self-exclusion. A permanent exclusion
// is stored with a nil ends_at, so it can never be lifted.
func (s *Server) handleRGSelfExclusion(w http.ResponseWriter, r *http.Request) {
	if s.responsible == nil {
		http.NotFound(w, r)
		return
	}
	identity, _ := api.IdentityFromContext(r.Context())
	var request struct {
		Duration string `json:"duration"`
		Confirm  *bool  `json:"confirm"`
	}
	if !decodeRGJSON(w, r, &request) {
		return
	}
	duration, ok := selfExclusionDurations[strings.TrimSpace(request.Duration)]
	if !ok {
		api.WriteError(w, r, http.StatusUnprocessableEntity, "RG_INVALID_REQUEST",
			"duration must be one of 6m, 1y, permanent")
		return
	}
	if request.Confirm == nil || !*request.Confirm {
		api.WriteError(w, r, http.StatusUnprocessableEntity, "RG_INVALID_REQUEST",
			"confirm must be true to start self-exclusion")
		return
	}
	restriction, err := s.responsible.StartSelfExclusion(r.Context(), identity.TenantID, identity.UserID,
		duration, identity.UserID)
	if err != nil {
		s.respondError(w, r, "rg self exclusion", err)
		return
	}
	api.WriteData(w, r, http.StatusCreated, restriction)
}

// maxRGSessionIDLen mirrors the responsible service bound so the handler can
// reject an oversized heartbeat before it reaches the database.
const maxRGSessionIDLen = 64

// validRGSessionID reports whether sessionID is non-empty, at most 64 bytes and
// limited to [A-Za-z0-9_-].
func validRGSessionID(sessionID string) bool {
	if sessionID == "" || len(sessionID) > maxRGSessionIDLen {
		return false
	}
	for i := 0; i < len(sessionID); i++ {
		c := sessionID[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// handleRGActivity applies one client heartbeat and returns the player's
// unacknowledged reminders so the H5 client can show them immediately.
func (s *Server) handleRGActivity(w http.ResponseWriter, r *http.Request) {
	if s.responsible == nil {
		http.NotFound(w, r)
		return
	}
	identity, _ := api.IdentityFromContext(r.Context())
	var request struct {
		SessionID string `json:"session_id"`
	}
	if !decodeRGJSON(w, r, &request) {
		return
	}
	if !validRGSessionID(request.SessionID) {
		api.WriteError(w, r, http.StatusBadRequest, "RG_INVALID_REQUEST",
			"session_id is required, at most 64 characters of [A-Za-z0-9_-]")
		return
	}
	reminders, err := s.responsible.RecordActivity(r.Context(), identity.TenantID, identity.UserID, request.SessionID)
	if err != nil {
		s.respondError(w, r, "rg activity", err)
		return
	}
	if reminders == nil {
		reminders = []responsible.Reminder{}
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{"reminders": reminders})
}

// handleRGAckReminder acknowledges one reminder owned by the player.
func (s *Server) handleRGAckReminder(w http.ResponseWriter, r *http.Request) {
	if s.responsible == nil {
		http.NotFound(w, r)
		return
	}
	identity, _ := api.IdentityFromContext(r.Context())
	if err := s.responsible.AckReminder(r.Context(), identity.TenantID, identity.UserID,
		r.PathValue("id")); err != nil {
		s.respondError(w, r, "rg ack reminder", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
