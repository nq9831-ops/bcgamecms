package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"bcgame/internal/agent"
	"bcgame/internal/api"
	"bcgame/internal/auth"
	"bcgame/internal/vip"
)

// credentials is the shared register/login payload.
type credentials struct {
	TenantID string `json:"tenant_id"`
	Username string `json:"username"`
	Password string `json:"password"`
	OTPCode  string `json:"otp_code"`
	// Consent is optional. Deployments that opt into the registration consent
	// gate require a valid doc/version pair; others ignore the field.
	Consent *auth.ConsentProof `json:"consent,omitempty"`
}

func (s *Server) tenantOr(payloadTenant string) string {
	if payloadTenant != "" {
		return payloadTenant
	}
	return s.cfg.DefaultTenant
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	var payload credentials
	if err := decodeJSON(w, r, &payload); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	tenantID := s.tenantOr(payload.TenantID)
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		result, apiErr, err := s.createRegistration(r.Context(), tenantID, "", payload)
		if apiErr != nil {
			api.WriteAPIError(w, r, apiErr)
			return
		}
		if err != nil {
			s.respondError(w, r, "register", err)
			return
		}
		writeRegistrationResult(w, r, result)
		return
	}
	requestHash, err := registrationRequestHash(tenantID, payload)
	if err != nil {
		s.respondError(w, r, "register request hash", err)
		return
	}
	claim, owner, apiErr := s.claimRegistration(r.Context(), tenantID, key, requestHash)
	if apiErr != nil {
		api.WriteAPIError(w, r, apiErr)
		return
	}
	if !owner {
		if claim.apiErr != nil {
			api.WriteAPIError(w, r, claim.apiErr)
			return
		}
		if claim.err != nil {
			s.respondError(w, r, "register replay", claim.err)
			return
		}
		writeRegistrationResult(w, r, claim.result)
		return
	}
	persistentOwner, record, err := s.authStore.ClaimRegistration(r.Context(), tenantID, key, requestHash)
	if errors.Is(err, auth.ErrRegistrationConflict) {
		claimAPIErr := api.Errorf(http.StatusConflict, api.CodeConflict, "idempotency key was reused with a different registration request")
		s.finishRegistration(tenantID, key, claim, nil, claimAPIErr, nil)
		api.WriteAPIError(w, r, claimAPIErr)
		return
	}
	if errors.Is(err, auth.ErrRegistrationInProgress) {
		claimAPIErr := api.Errorf(http.StatusConflict, "REGISTRATION_IN_PROGRESS", "registration is still in progress")
		s.finishRegistration(tenantID, key, claim, nil, claimAPIErr, nil)
		api.WriteAPIError(w, r, claimAPIErr)
		return
	}
	if err != nil {
		s.finishRegistration(tenantID, key, claim, nil, nil, err)
		s.respondError(w, r, "claim registration", err)
		return
	}
	if !persistentOwner {
		result, replayErr := s.replayRegistration(r.Context(), tenantID, payload, record.UserID)
		if replayErr == nil {
			replayErr = s.authStore.CompleteRegistration(r.Context(), tenantID, key, record.UserID)
		}
		s.finishRegistration(tenantID, key, claim, result, nil, replayErr)
		if replayErr != nil {
			s.respondError(w, r, "register replay", replayErr)
			return
		}
		writeRegistrationResult(w, r, result)
		return
	}

	result, apiErr, err := s.createRegistration(r.Context(), tenantID, key, payload)
	if apiErr == nil && err == nil {
		if completeErr := s.authStore.CompleteRegistration(r.Context(), tenantID, key, result.UserID); completeErr != nil {
			err = completeErr
		}
	}
	if apiErr != nil {
		_ = s.authStore.AbandonRegistration(r.Context(), tenantID, key)
	}
	s.finishRegistration(tenantID, key, claim, result, apiErr, err)
	if apiErr != nil {
		api.WriteAPIError(w, r, apiErr)
		return
	}
	if err != nil {
		s.respondError(w, r, "register", err)
		return
	}
	writeRegistrationResult(w, r, result)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var payload credentials
	if err := decodeJSON(w, r, &payload); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	tenantID := s.tenantOr(payload.TenantID)
	access, refresh, err := s.auth.LoginWithSession(r.Context(), tenantID, payload.Username, payload.Password)
	if errors.Is(err, auth.Err2FARequired) && strings.TrimSpace(payload.OTPCode) != "" {
		access, refresh, err = s.auth.LoginWithTOTP(r.Context(), tenantID, payload.Username, payload.Password, strings.TrimSpace(payload.OTPCode))
	}
	if err != nil {
		switch {
		case errors.Is(err, auth.Err2FARequired):
			api.WriteError(w, r, http.StatusUnauthorized, "TOTP_REQUIRED", "totp code is required")
		case errors.Is(err, auth.Err2FAInvalidCode):
			api.WriteError(w, r, http.StatusUnauthorized, "INVALID_CODE", "invalid totp code")
		case errors.Is(err, auth.ErrAccountLocked):
			api.WriteError(w, r, http.StatusForbidden, "ACCOUNT_LOCKED", "account is locked")
		case errors.Is(err, auth.ErrInvalidCredentials):
			api.WriteError(w, r, http.StatusUnauthorized, "INVALID_CREDENTIALS", "invalid credentials")
		default:
			s.respondError(w, r, "login", err)
		}
		return
	}
	s.writeTokenPair(w, r, http.StatusOK, access, refresh, false)
}

func (s *Server) writeTokenPair(w http.ResponseWriter, r *http.Request, status int, access, refresh string, registration bool) {
	sess, err := s.sessions.Validate(r.Context(), access)
	if err != nil {
		s.respondError(w, r, "issued session validation", err)
		return
	}
	data := map[string]any{
		"access_token":  access,
		"refresh_token": refresh,
		"token_type":    "Bearer",
		"expires_in":    900,
	}
	if registration {
		data["user_id"] = sess.UserID
	} else {
		data["user"] = map[string]string{"id": sess.UserID, "tenant_id": sess.TenantID}
	}
	api.WriteData(w, r, status, data)
}

func (s *Server) handleRefresh(w http.ResponseWriter, r *http.Request) {
	var payload struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := decodeJSON(w, r, &payload); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	if strings.TrimSpace(payload.RefreshToken) == "" {
		api.WriteError(w, r, http.StatusUnauthorized, api.CodeUnauthenticated, "invalid or expired session")
		return
	}
	access, refresh, err := s.auth.RefreshSession(r.Context(), payload.RefreshToken)
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrSessionReuse):
			s.logger.Warn("gateway: refresh replay detected", "request_id", api.RequestIDFromContext(r.Context()))
			api.WriteError(w, r, http.StatusUnauthorized, "REFRESH_REUSED", "refresh token was reused")
		case errors.Is(err, auth.ErrSessionInvalid), errors.Is(err, auth.ErrSessionRevoked), errors.Is(err, auth.ErrSessionExpired):
			api.WriteError(w, r, http.StatusUnauthorized, api.CodeUnauthenticated, "invalid or expired session")
		default:
			s.respondError(w, r, "refresh", err)
		}
		return
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{
		"access_token":  access,
		"refresh_token": refresh,
		"expires_in":    900,
		"token_type":    "Bearer",
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	var payload struct {
		RefreshToken string `json:"refresh_token"`
		AccessToken  string `json:"access_token"`
	}
	if err := decodeJSON(w, r, &payload); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	if strings.TrimSpace(payload.RefreshToken) == "" {
		api.WriteError(w, r, http.StatusBadRequest, api.CodeValidationFailed, "refresh_token is required")
		return
	}
	userID, err := s.auth.Logout(r.Context(), payload.RefreshToken, payload.AccessToken)
	if err != nil {
		if errors.Is(err, auth.ErrSessionInvalid) {
			api.WriteError(w, r, http.StatusUnauthorized, api.CodeUnauthenticated, "invalid session credentials")
			return
		}
		s.respondError(w, r, "logout", err)
		return
	}
	if userID != "" {
		s.logger.Info("gateway: session logout", "request_id", api.RequestIDFromContext(r.Context()), "user_id", userID)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAdminRevoke(w http.ResponseWriter, r *http.Request) {
	var payload struct {
		UserID    string `json:"user_id"`
		SessionID string `json:"session_id"`
	}
	if err := decodeJSON(w, r, &payload); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	payload.UserID = strings.TrimSpace(payload.UserID)
	payload.SessionID = strings.TrimSpace(payload.SessionID)
	if (payload.UserID == "") == (payload.SessionID == "") {
		api.WriteError(w, r, http.StatusBadRequest, api.CodeValidationFailed, "exactly one of user_id or session_id is required")
		return
	}
	var err error
	if payload.UserID != "" {
		err = s.auth.RevokeUserSessions(r.Context(), payload.UserID)
	} else {
		err = s.auth.RevokeSessionByID(r.Context(), payload.SessionID)
	}
	if err != nil {
		s.respondError(w, r, "admin session revoke", err)
		return
	}
	s.logger.Info("gateway: admin session revoke",
		"request_id", api.RequestIDFromContext(r.Context()),
		"actor", s.cfg.AdminActor,
		"user_id", payload.UserID,
		"session_id", payload.SessionID)
	api.WriteData(w, r, http.StatusOK, map[string]bool{"revoked": true})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	user, err := s.users.Get(r.Context(), identity.UserID)
	if err != nil {
		s.respondError(w, r, "me", err)
		return
	}
	phoneMasked, emailMasked := "", ""
	if phone, email, err := s.authStore.GetMaskedContact(r.Context(), identity.UserID); err == nil {
		phoneMasked, emailMasked = phone, email
	} else if !errors.Is(err, auth.ErrKeyringMissing) {
		s.respondError(w, r, "me contact", err)
		return
	}
	vipView := map[string]any{"level": user.VIPLevel, "name": "", "rebate_bp": 0}
	if member, err := s.vip.GetMemberForTenant(r.Context(), identity.TenantID, identity.UserID); err == nil {
		vipView["level"] = member.Level
		tiers, tierErr := s.vip.ListTiersForTenant(r.Context(), identity.TenantID)
		if tierErr != nil {
			s.respondError(w, r, "me vip tiers", tierErr)
			return
		}
		for _, tier := range tiers {
			if tier.Level == member.Level {
				vipView["name"] = tier.Name
				vipView["rebate_bp"] = tier.RebateBP
				break
			}
		}
	} else if !errors.Is(err, vip.ErrNotFound) {
		s.respondError(w, r, "me vip", err)
		return
	}
	period := time.Now().UTC().Format("2006-01")
	monthly, err := s.vip.MonthlySummaryForTenant(r.Context(), identity.TenantID, identity.UserID, user.Currency, period)
	if err != nil && !errors.Is(err, vip.ErrBetsPoolRequired) {
		s.respondError(w, r, "me vip monthly", err)
		return
	}
	vipMonthly := map[string]any{
		"period": period, "growth_minor": monthly.GrowthMinor,
		"rebate_minor": monthly.RebateMinor, "currency": monthly.Currency,
		"growth_available": !errors.Is(err, vip.ErrBetsPoolRequired),
	}
	agentView := map[string]any{"code": ""}
	if summary, err := s.agent.AgentSummaryForTenant(r.Context(), identity.TenantID, identity.UserID, user.Currency); err == nil {
		agentView["code"] = summary.AgentCode
	} else if !errors.Is(err, agent.ErrNotAgent) {
		s.respondError(w, r, "me agent", err)
		return
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{
		"id":            user.ID,
		"tenant_id":     user.TenantID,
		"username":      user.Username,
		"status":        user.Status,
		"kyc_level":     user.KYCLevel,
		"vip_level":     vipView["level"],
		"locale":        user.Locale,
		"currency":      user.Currency,
		"registered_at": user.RegisteredAt.UTC(),
		"phone_masked":  phoneMasked,
		"email_masked":  emailMasked,
		"vip":           vipView["level"],
		"vip_detail":    vipView,
		"vip_monthly":   vipMonthly,
		"agent":         agentView,
	})
}

// decodeJSON caps the body size before decoding.
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
	return json.NewDecoder(r.Body).Decode(dst)
}

func writeDecodeError(w http.ResponseWriter, r *http.Request, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		api.WriteError(w, r, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "request body exceeds the size limit")
		return
	}
	api.WriteError(w, r, http.StatusBadRequest, api.CodeBadRequest, "invalid request body")
}
