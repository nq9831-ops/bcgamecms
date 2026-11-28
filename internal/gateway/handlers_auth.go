package gateway

import (
	"crypto/sha256"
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
	userID, err := s.auth.Register(r.Context(), tenantID, payload.Username, payload.Password)
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrUsernameTaken):
			api.WriteError(w, r, http.StatusConflict, "USERNAME_TAKEN", "username already taken")
		case strings.HasPrefix(err.Error(), "auth: username"), strings.HasPrefix(err.Error(), "auth: password"):
			api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed,
				strings.TrimPrefix(err.Error(), "auth: "))
		default:
			s.respondError(w, r, "register", err)
		}
		return
	}
	// Lazy primary wallet, mirroring the standalone auth command: a failure
	// must not block registration because the wallet is recreated on demand.
	if _, err := s.ledger.CreateAccount(r.Context(), tenantID, userID, s.cfg.DefaultCurrency); err != nil {
		s.logger.Error("gateway: create primary wallet",
			"request_id", api.RequestIDFromContext(r.Context()),
			"tenant_id", tenantID, "user_id", userID, "err", err)
	}
	api.WriteData(w, r, http.StatusCreated, map[string]string{"user_id": userID})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var payload credentials
	if err := decodeJSON(w, r, &payload); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	// auth.Service currently mints an access token it does not persist; the
	// refresh credential is the only server-verifiable token until W02 adds
	// access-token sessions, so the login response hands that token to the
	// client as its bearer credential.
	_, refresh, err := s.auth.Login(r.Context(), s.tenantOr(payload.TenantID), payload.Username, payload.Password)
	if errors.Is(err, auth.Err2FARequired) && strings.TrimSpace(payload.OTPCode) != "" {
		_, refresh, err = s.auth.LoginWithTOTP(r.Context(), s.tenantOr(payload.TenantID), payload.Username, payload.Password, strings.TrimSpace(payload.OTPCode))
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
	hash := sha256.Sum256([]byte(refresh))
	sess, err := s.sessions.Lookup(r.Context(), hash)
	if err != nil {
		s.respondError(w, r, "login session lookup", err)
		return
	}
	expiresIn := int(time.Until(sess.ExpiresAt).Seconds())
	if expiresIn < 0 {
		expiresIn = 0
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{
		"access_token": refresh,
		"token_type":   "Bearer",
		"expires_in":   expiresIn,
		"user": map[string]string{
			"id":        sess.UserID,
			"tenant_id": sess.TenantID,
		},
	})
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
	if member, err := s.vip.GetMember(r.Context(), identity.UserID); err == nil {
		vipView["level"] = member.Level
		tiers, tierErr := s.vip.ListTiers(r.Context())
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
	agentView := map[string]any{"code": ""}
	if summary, err := s.agent.AgentSummary(r.Context(), identity.UserID, user.Currency); err == nil {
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
