package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"bcgame/internal/api"
	"bcgame/internal/responsible"
)

// ResponsibleService is the responsible-gambling surface the admin API needs.
// *responsible.Service satisfies it; handler tests inject a fake.
type ResponsibleService interface {
	AdminStatus(ctx context.Context, tenantID, userID, currency string) (responsible.Status, error)
	AdminSetLimit(ctx context.Context, tenantID, userID, currency string, kind responsible.Kind, period responsible.Period, value *int64, actor, ip string) error
	AdminForceCoolingOff(ctx context.Context, tenantID, userID string, duration time.Duration, reason, actor, ip string) (responsible.Restriction, error)
}

// adminCoolingOffDurations maps the public duration enum onto the whitelisted
// windows of responsible.Service.
var adminCoolingOffDurations = map[string]time.Duration{
	"24h": 24 * time.Hour,
	"7d":  7 * 24 * time.Hour,
	"30d": 30 * 24 * time.Hour,
}

// handleRGAdminStatus returns the operator view of one player's restrictions,
// limits, pending changes, usage and reminders for a currency (default CNY).
func (s *Store) handleRGAdminStatus(w http.ResponseWriter, r *http.Request) {
	if s.responsible == nil {
		writeAdminError(w, r, http.StatusServiceUnavailable, "RG_UNAVAILABLE", "responsible gambling is not configured")
		return
	}
	tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if tenantID == "" {
		writeAdminError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	currency := strings.TrimSpace(r.URL.Query().Get("currency"))
	if currency == "" {
		currency = "CNY"
	}
	status, err := s.responsible.AdminStatus(r.Context(), tenantID, r.PathValue("id"), currency)
	if err != nil {
		writeResponsibleAdminError(w, r, err)
		return
	}
	writeAdminJSON(w, http.StatusOK, status)
}

// handleRGAdminSetLimit applies an operator limit change immediately. The
// service rejects changes for self-excluded users with RG_RESTRICTION_ACTIVE
// and rejects raising or removing an active limit with
// RG_ADMIN_RELAX_FORBIDDEN; violations keep their status and code in the
// admin error envelope.
func (s *Store) handleRGAdminSetLimit(w http.ResponseWriter, r *http.Request) {
	if s.responsible == nil {
		writeAdminError(w, r, http.StatusServiceUnavailable, "RG_UNAVAILABLE", "responsible gambling is not configured")
		return
	}
	var request struct {
		TenantID string `json:"tenant_id"`
		Currency string `json:"currency"`
		Kind     int16  `json:"kind"`
		Period   int16  `json:"period"`
		Value    *int64 `json:"value"`
	}
	if !decodeResponsibleAdminJSON(w, r, &request) {
		return
	}
	tenantID, ok := responsibleAdminTenant(w, r, request.TenantID)
	if !ok {
		return
	}
	if request.Kind == 0 || request.Period == 0 {
		writeAdminError(w, r, http.StatusBadRequest, "RG_INVALID_REQUEST", "kind and period are required")
		return
	}
	currency := strings.TrimSpace(request.Currency)
	if currency == "" {
		currency = "CNY"
	}
	if err := s.responsible.AdminSetLimit(r.Context(), tenantID, r.PathValue("id"), currency,
		responsible.Kind(request.Kind), responsible.Period(request.Period), request.Value,
		adminActor(r), api.ClientIP(r)); err != nil {
		writeResponsibleAdminError(w, r, err)
		return
	}
	writeAdminJSON(w, http.StatusOK, map[string]string{"status": "applied"})
}

// handleRGAdminCoolingOff forces a cooling-off period with a mandatory reason.
// An active restriction may only be extended, never shortened or lifted.
func (s *Store) handleRGAdminCoolingOff(w http.ResponseWriter, r *http.Request) {
	if s.responsible == nil {
		writeAdminError(w, r, http.StatusServiceUnavailable, "RG_UNAVAILABLE", "responsible gambling is not configured")
		return
	}
	var request struct {
		TenantID string `json:"tenant_id"`
		Duration string `json:"duration"`
		Reason   string `json:"reason"`
	}
	if !decodeResponsibleAdminJSON(w, r, &request) {
		return
	}
	tenantID, ok := responsibleAdminTenant(w, r, request.TenantID)
	if !ok {
		return
	}
	duration, ok := adminCoolingOffDurations[strings.TrimSpace(request.Duration)]
	if !ok {
		writeAdminError(w, r, http.StatusUnprocessableEntity, "RG_INVALID_REQUEST", "duration must be one of 24h, 7d, 30d")
		return
	}
	reason := strings.TrimSpace(request.Reason)
	if reason == "" {
		writeAdminError(w, r, http.StatusUnprocessableEntity, "RG_INVALID_REQUEST", "reason is required")
		return
	}
	restriction, err := s.responsible.AdminForceCoolingOff(r.Context(), tenantID, r.PathValue("id"),
		duration, reason, adminActor(r), api.ClientIP(r))
	if err != nil {
		writeResponsibleAdminError(w, r, err)
		return
	}
	writeAdminJSON(w, http.StatusOK, restriction)
}

// responsibleAdminTenant resolves the tenant from the JSON body, falling back
// to the query string, and rejects a missing value.
func responsibleAdminTenant(w http.ResponseWriter, r *http.Request, bodyTenantID string) (string, bool) {
	tenantID := strings.TrimSpace(bodyTenantID)
	if tenantID == "" {
		tenantID = strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	}
	if tenantID == "" {
		writeAdminError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return "", false
	}
	return tenantID, true
}

// decodeResponsibleAdminJSON decodes exactly one JSON object and rejects
// unknown fields so a typo cannot silently change the request.
func decodeResponsibleAdminJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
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

// writeResponsibleAdminError maps responsible-gambling errors onto the admin
// error envelope: violations keep their status and code, invalid requests map
// to RG_INVALID_REQUEST and anything else stays a neutral 500.
func writeResponsibleAdminError(w http.ResponseWriter, r *http.Request, err error) {
	var violation *responsible.Violation
	switch {
	case errors.As(err, &violation):
		writeAdminError(w, r, violation.HTTPStatus, violation.Code, violation.Message())
	case errors.Is(err, responsible.ErrInvalidLimit):
		writeAdminError(w, r, http.StatusBadRequest, "RG_INVALID_REQUEST", "invalid responsible-gambling request")
	case errors.Is(err, responsible.ErrInvalidRestriction):
		writeAdminError(w, r, http.StatusUnprocessableEntity, "RG_INVALID_REQUEST", "invalid responsible-gambling request")
	default:
		writeAdminError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "responsible-gambling operation failed")
	}
}
