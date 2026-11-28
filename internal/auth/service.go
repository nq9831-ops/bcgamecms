package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"time"
)

const refreshTTL = 30 * 24 * time.Hour

type Service struct {
	store *Store
}

func NewService(store *Store) *Service {
	return &Service{store: store}
}

func (s *Service) Register(ctx context.Context, tenantID, username, password string) (string, error) {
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
	return s.store.CreateUser(ctx, tenantID, username, hash)
}

// Login verifies credentials and issues opaque access + refresh tokens. A
// missing account and a wrong password both return ErrInvalidCredentials to
// prevent account enumeration (AUTH-020). Five consecutive failures lock the
// account for 15 minutes.
func (s *Service) Login(ctx context.Context, tenantID, username, password string) (accessToken, refreshToken string, err error) {
	cred, err := s.store.GetCredential(ctx, tenantID, username)
	if err != nil {
		return "", "", ErrInvalidCredentials
	}
	if cred.lockedUntil != nil && cred.lockedUntil.After(time.Now()) {
		return "", "", ErrAccountLocked
	}
	if !VerifyPassword(cred.passwordHash, password) {
		_ = s.store.RecordLoginFailure(ctx, cred.userID)
		return "", "", ErrInvalidCredentials
	}
	_ = s.store.ClearLoginFailures(ctx, cred.userID)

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
	if err := s.store.CreateSession(ctx, sessionID, cred.userID, refreshHash[:], sessionID, time.Now().Add(refreshTTL)); err != nil {
		return "", "", err
	}
	return access, refresh, nil
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("auth: token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
