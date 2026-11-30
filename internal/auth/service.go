package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"time"

	"bcgame/internal/cryptox"
)

const refreshTTL = 30 * 24 * time.Hour

// Service implements the account security flows. It keeps the legacy
// password-only API untouched for callers such as cmd/auth while the
// security-hardened flows (TOTP, rotating session tokens, encrypted PII) are
// exposed as additive methods.
type Service struct {
	store *Store
	keys  *cryptox.Keyring
	// now is the clock; tests replace it to pin TOTP windows.
	now func() time.Time
}

// NewService builds a Service without a PII keyring. It is the legacy
// constructor kept for API compatibility: 2FA and PII methods return
// ErrKeyringMissing, and the original login/session behavior is unchanged.
func NewService(store *Store) *Service {
	return &Service{store: store, now: time.Now}
}

// NewServiceWithKeyring builds a Service with field-level PII encryption.
func NewServiceWithKeyring(store *Store, keys *cryptox.Keyring) *Service {
	return &Service{store: store, keys: keys, now: time.Now}
}

// Register validates policy and creates a user with their credential.
func (s *Service) Register(ctx context.Context, tenantID, username, password string) (string, error) {
	return s.register(ctx, tenantID, username, password, "")
}

func (s *Service) RegisterWithIdempotency(ctx context.Context, tenantID, username, password, idempotencyKey string) (string, error) {
	return s.register(ctx, tenantID, username, password, idempotencyKey)
}

func (s *Service) register(ctx context.Context, tenantID, username, password, idempotencyKey string) (string, error) {
	if err := ValidateUsername(username); err != nil {
		return "", err
	}
	if err := ValidatePasswordPolicy(password); err != nil {
		return "", err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return "", err
	}
	if idempotencyKey != "" {
		return s.store.CreateUserWithRegistration(ctx, tenantID, username, hash, idempotencyKey)
	}
	return s.store.CreateUser(ctx, tenantID, username, hash)
}

// Login verifies credentials and issues opaque access + refresh tokens. A
// missing account and a wrong password both return ErrInvalidCredentials to
// prevent account enumeration (AUTH-020). Five consecutive failures lock the
// account for 15 minutes. Accounts with active TOTP get Err2FARequired and
// must use LoginWithTOTP.
//
// This is the legacy compatibility path: its tokens are not recorded in
// session_tokens, so they cannot be refreshed, revoked or validated by the
// new gateway. New clients should call LoginWithSession (or LoginWithTOTP)
// instead; existing tokens keep working for callers that only store them.
func (s *Service) Login(ctx context.Context, tenantID, username, password string) (accessToken, refreshToken string, err error) {
	cred, err := s.authenticate(ctx, tenantID, username, password)
	if err != nil {
		return "", "", err
	}
	enabled, err := s.store.TOTPEnabled(ctx, cred.userID)
	if err != nil {
		return "", "", err
	}
	if enabled {
		return "", "", Err2FARequired
	}
	if err := s.store.ClearLoginFailures(ctx, cred.userID); err != nil {
		return "", "", err
	}

	access, err := randomToken()
	if err != nil {
		return "", "", err
	}
	refresh, err := randomToken()
	if err != nil {
		return "", "", err
	}
	refreshHash := sha256.Sum256([]byte(refresh))
	sessionID, err := randomToken()
	if err != nil {
		return "", "", err
	}
	if err := s.store.CreateSession(ctx, sessionID, cred.userID, refreshHash[:], sessionID, s.now().Add(refreshTTL)); err != nil {
		return "", "", err
	}
	return access, refresh, nil
}

// authenticate runs the shared password + lockout checks.
func (s *Service) authenticate(ctx context.Context, tenantID, username, password string) (credential, error) {
	cred, err := s.store.GetCredential(ctx, tenantID, username)
	if err != nil {
		return credential{}, ErrInvalidCredentials
	}
	if cred.lockedUntil != nil && cred.lockedUntil.After(s.now()) {
		return credential{}, ErrAccountLocked
	}
	if !VerifyPassword(cred.passwordHash, password) {
		_ = s.store.RecordLoginFailure(ctx, cred.userID)
		return credential{}, ErrInvalidCredentials
	}
	return cred, nil
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("auth: token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
