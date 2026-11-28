package gateway

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"bcgame/internal/api"
	"bcgame/internal/auth"
)

// credentials is the shared register/login payload.
type credentials struct {
	TenantID string `json:"tenant_id"`
	Username string `json:"username"`
	Password string `json:"password"`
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
		api.WriteError(w, r, http.StatusBadRequest, api.CodeBadRequest, "invalid request body")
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
		api.WriteError(w, r, http.StatusBadRequest, api.CodeBadRequest, "invalid request body")
		return
	}
	// auth.Service currently mints an access token it does not persist; the
	// refresh credential is the only server-verifiable token until W02 adds
	// access-token sessions, so the login response hands that token to the
	// client as its bearer credential.
	_, refresh, err := s.auth.Login(r.Context(), s.tenantOr(payload.TenantID), payload.Username, payload.Password)
	if err != nil {
		switch {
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
	api.WriteData(w, r, http.StatusOK, map[string]any{
		"id":            user.ID,
		"tenant_id":     user.TenantID,
		"username":      user.Username,
		"status":        user.Status,
		"kyc_level":     user.KYCLevel,
		"vip_level":     user.VIPLevel,
		"locale":        user.Locale,
		"currency":      user.Currency,
		"registered_at": user.RegisteredAt.UTC(),
	})
}

// decodeJSON caps the body size before decoding.
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
	return json.NewDecoder(r.Body).Decode(dst)
}
