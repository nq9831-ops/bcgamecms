package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"bcgame/internal/api"
	"bcgame/internal/auth"
)

type registrationResult struct {
	UserID       string
	AccessToken  string
	RefreshToken string
}

type registrationClaim struct {
	requestHash string
	done        chan struct{}
	result      *registrationResult
	apiErr      *api.APIError
	err         error
}

func registrationRequestHash(tenantID string, payload credentials) (string, error) {
	raw, err := json.Marshal(struct {
		TenantID string             `json:"tenant_id"`
		Username string             `json:"username"`
		Password string             `json:"password"`
		OTPCode  string             `json:"otp_code"`
		Consent  *auth.ConsentProof `json:"consent,omitempty"`
	}{tenantID, payload.Username, payload.Password, payload.OTPCode, payload.Consent})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func validateRegistrationKey(key string) *api.APIError {
	if key == "" {
		return api.Errorf(http.StatusBadRequest, api.CodeBadRequest, "Idempotency-Key header is required")
	}
	if len(key) > 255 || strings.TrimSpace(key) != key {
		return api.Errorf(http.StatusBadRequest, api.CodeValidationFailed, "invalid Idempotency-Key header")
	}
	for index := 0; index < len(key); index++ {
		if key[index] < 0x20 || key[index] == 0x7f {
			return api.Errorf(http.StatusBadRequest, api.CodeValidationFailed, "invalid Idempotency-Key header")
		}
	}
	return nil
}

// claimRegistration serializes one tenant/key operation. Only successful
// claims remain cached; a failed validation or registration can be retried.
func (s *Server) claimRegistration(ctx context.Context, tenantID, key, requestHash string) (*registrationClaim, bool, *api.APIError) {
	if apiErr := validateRegistrationKey(key); apiErr != nil {
		return nil, false, apiErr
	}
	lookup := tenantID + "\x00" + key

	s.registrationMu.Lock()
	if existing := s.registrations[lookup]; existing != nil {
		s.registrationMu.Unlock()
		if existing.requestHash != requestHash {
			return nil, false, api.Errorf(http.StatusConflict, api.CodeConflict,
				"idempotency key was reused with a different registration request")
		}
		select {
		case <-existing.done:
			return existing, false, nil
		case <-ctx.Done():
			return nil, false, api.Errorf(http.StatusRequestTimeout, "REQUEST_TIMEOUT", "registration is still in progress")
		}
	}
	claim := &registrationClaim{requestHash: requestHash, done: make(chan struct{})}
	s.registrations[lookup] = claim
	s.registrationMu.Unlock()
	return claim, true, nil
}

func (s *Server) finishRegistration(tenantID, key string, claim *registrationClaim, result *registrationResult, apiErr *api.APIError, err error) {
	s.registrationMu.Lock()
	claim.result = result
	claim.apiErr = apiErr
	claim.err = err
	if result == nil {
		delete(s.registrations, tenantID+"\x00"+key)
	}
	close(claim.done)
	s.registrationMu.Unlock()
}

func (s *Server) createRegistration(ctx context.Context, tenantID, idempotencyKey string, payload credentials) (*registrationResult, *api.APIError, error) {
	// The proof is carried through the additive auth methods even when empty:
	// an injected checker must see the missing proof and reject it.
	var proof auth.ConsentProof
	if payload.Consent != nil {
		proof = *payload.Consent
	}
	var userID string
	var err error
	if idempotencyKey != "" {
		userID, err = s.auth.RegisterWithIdempotencyAndConsent(ctx, tenantID, payload.Username, payload.Password, idempotencyKey, proof)
	} else {
		userID, err = s.auth.RegisterWithConsent(ctx, tenantID, payload.Username, payload.Password, proof)
	}
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrRegistrationConflict):
			return nil, api.Errorf(http.StatusConflict, api.CodeConflict, "registration idempotency claim changed"), nil
		case errors.Is(err, auth.ErrUsernameTaken):
			return nil, api.Errorf(http.StatusConflict, "USERNAME_TAKEN", "username already taken"), nil
		case strings.HasPrefix(err.Error(), "auth: username"), strings.HasPrefix(err.Error(), "auth: password"):
			return nil, api.Errorf(http.StatusUnprocessableEntity, api.CodeValidationFailed,
				strings.TrimPrefix(err.Error(), "auth: ")), nil
		default:
			return nil, nil, err
		}
	}
	// Lazy primary wallet, mirroring the standalone auth command: a failure
	// must not block registration because the wallet is recreated on demand.
	if _, err := s.ledger.CreateAccount(ctx, tenantID, userID, s.cfg.DefaultCurrency); err != nil {
		s.logger.Error("gateway: create primary wallet",
			"request_id", api.RequestIDFromContext(ctx),
			"tenant_id", tenantID, "user_id", userID, "err", err)
	}
	access, refresh, err := s.auth.LoginWithSession(ctx, tenantID, payload.Username, payload.Password)
	if err != nil {
		return nil, nil, err
	}
	sess, err := s.sessions.Validate(ctx, access)
	if err != nil {
		return nil, nil, err
	}
	return &registrationResult{UserID: sess.UserID, AccessToken: access, RefreshToken: refresh}, nil, nil
}

func (s *Server) replayRegistration(ctx context.Context, tenantID string, payload credentials, userID string) (*registrationResult, error) {
	if userID == "" {
		return nil, errors.New("gateway: registration replay has no user")
	}
	access, refresh, err := s.auth.LoginWithSession(ctx, tenantID, payload.Username, payload.Password)
	if err != nil {
		return nil, err
	}
	sess, err := s.sessions.Validate(ctx, access)
	if err != nil {
		return nil, err
	}
	if sess.UserID != userID {
		return nil, errors.New("gateway: registration replay user mismatch")
	}
	return &registrationResult{UserID: userID, AccessToken: access, RefreshToken: refresh}, nil
}

func writeRegistrationResult(w http.ResponseWriter, r *http.Request, result *registrationResult) {
	api.WriteData(w, r, http.StatusCreated, map[string]any{
		"user_id":       result.UserID,
		"access_token":  result.AccessToken,
		"refresh_token": result.RefreshToken,
		"token_type":    "Bearer",
		"expires_in":    900,
	})
}
