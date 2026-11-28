package auth

import (
	"context"
	"errors"
	"testing"
	"time"

	"bcgame/internal/twofa"
)

// TestSecurityLifecycle walks the whole W02 flow end to end:
// enroll → activate → 2FA login challenge → refresh rotation → revoke →
// old tokens invalid, with PII resting as ciphertext.
func TestSecurityLifecycle(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")

	secret, uri, err := s.EnrollTOTP(ctx, "t1", userID)
	if err != nil {
		t.Fatalf("enroll: %v", err)
	}
	if uri == "" {
		t.Fatal("enroll must return an otpauth URI")
	}

	s.now = func() time.Time { return baseTime }
	activateCode, _ := twofa.GenerateCode(secret, baseTime)
	if err := s.ActivateTOTP(ctx, userID, activateCode); err != nil {
		t.Fatalf("activate: %v", err)
	}

	// Password alone must not open a session once 2FA is active.
	if _, _, err := s.LoginWithSession(ctx, "t1", "alice", "Str0ng!Passw0rd"); !errors.Is(err, Err2FARequired) {
		t.Fatalf("password-only login = %v, want Err2FARequired", err)
	}

	loginAt := baseTime.Add(30 * time.Second)
	s.now = func() time.Time { return loginAt }
	loginCode, _ := twofa.GenerateCode(secret, loginAt)
	access, refresh, err := s.LoginWithTOTP(ctx, "t1", "alice", "Str0ng!Passw0rd", loginCode)
	if err != nil {
		t.Fatalf("2fa login: %v", err)
	}
	if got, err := s.ValidateAccessToken(ctx, access); err != nil || got != userID {
		t.Fatalf("validate access = %q, %v", got, err)
	}

	rotatedAccess, _, err := s.RefreshSession(ctx, refresh)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if _, err := s.ValidateAccessToken(ctx, rotatedAccess); err != nil {
		t.Fatalf("rotated access: %v", err)
	}
	// Old refresh replayed → family revoked.
	if _, _, err := s.RefreshSession(ctx, refresh); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("replayed refresh = %v, want ErrSessionRevoked", err)
	}
	if _, err := s.ValidateAccessToken(ctx, rotatedAccess); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("access after family revoke = %v, want ErrSessionRevoked", err)
	}

	// Fresh login, explicit revoke, both token kinds die.
	nextAt := loginAt.Add(30 * time.Second)
	s.now = func() time.Time { return nextAt }
	nextCode, _ := twofa.GenerateCode(secret, nextAt)
	access2, refresh2, err := s.LoginWithTOTP(ctx, "t1", "alice", "Str0ng!Passw0rd", nextCode)
	if err != nil {
		t.Fatalf("second 2fa login: %v", err)
	}
	if err := s.RevokeSession(ctx, refresh2); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if _, err := s.ValidateAccessToken(ctx, access2); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("access after revoke = %v, want ErrSessionRevoked", err)
	}
	if _, _, err := s.RefreshSession(ctx, refresh2); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("refresh after revoke = %v, want ErrSessionRevoked", err)
	}

	// PII at rest is ciphertext.
	if err := s.SetContact(ctx, userID, "+8613800138000", "alice@example.com"); err != nil {
		t.Fatalf("set contact: %v", err)
	}
	var phoneCipher string
	if err := s.store.pool.QueryRow(ctx,
		`SELECT phone_cipher FROM users WHERE id = $1`, userID).Scan(&phoneCipher); err != nil {
		t.Fatalf("query phone cipher: %v", err)
	}
	if phoneCipher == "" || phoneCipher == "+8613800138000" {
		t.Fatal("phone must be stored as ciphertext, not plaintext")
	}
}
