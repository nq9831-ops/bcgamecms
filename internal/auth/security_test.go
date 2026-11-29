package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"bcgame/internal/twofa"
)

// baseTime is a fixed clock for every deterministic TOTP test.
var baseTime = time.Unix(1_700_000_000, 0).UTC()

// enrollAndActivate runs enroll → activate at baseTime and returns the secret.
func enrollAndActivate(t *testing.T, s *Service, tenant, userID string) string {
	t.Helper()
	ctx := context.Background()
	secret, _, err := s.EnrollTOTP(ctx, tenant, userID)
	if err != nil {
		t.Fatalf("enroll: %v", err)
	}
	s.now = func() time.Time { return baseTime }
	code, err := twofa.GenerateCode(secret, baseTime)
	if err != nil {
		t.Fatalf("generate activation code: %v", err)
	}
	if err := s.ActivateTOTP(ctx, userID, code); err != nil {
		t.Fatalf("activate: %v", err)
	}
	return secret
}

func TestEnrollTOTPStoresEncryptedSecret(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")

	secret, uri, err := s.EnrollTOTP(ctx, "t1", userID)
	if err != nil {
		t.Fatalf("enroll: %v", err)
	}
	if len(secret) != 32 {
		t.Fatalf("secret length = %d, want 32 base32 chars", len(secret))
	}
	if !strings.HasPrefix(uri, "otpauth://totp/") {
		t.Fatalf("uri = %q, want otpauth://totp/ prefix", uri)
	}
	if !strings.Contains(uri, "secret="+secret) {
		t.Fatal("otpauth URI must carry the secret for the authenticator app")
	}

	var enc string
	var status int16
	if err := s.store.pool.QueryRow(ctx,
		`SELECT secret_enc, status FROM user_2fa WHERE user_id = $1`, userID).Scan(&enc, &status); err != nil {
		t.Fatalf("query user_2fa: %v", err)
	}
	if status != 1 {
		t.Fatalf("status = %d, want 1 (待激活)", status)
	}
	if strings.Contains(enc, secret) {
		t.Fatal("secret_enc must not contain the plaintext secret")
	}
	if !strings.HasPrefix(enc, "v1:") {
		t.Fatalf("secret_enc = %q, want cryptox v1 ciphertext", enc)
	}
	dec, err := s.keys.DecryptString(enc)
	if err != nil || dec != secret {
		t.Fatalf("decrypted secret = %q, %v; want %q", dec, err, secret)
	}
}

func TestEnrollTOTPRequiresKeyring(t *testing.T) {
	s := setupAuth(t)
	userID := registerUser(t, s, "t1", "alice")

	plain := NewService(s.store)
	if _, _, err := plain.EnrollTOTP(context.Background(), "t1", userID); !errors.Is(err, ErrKeyringMissing) {
		t.Fatalf("enroll without keyring error = %v, want ErrKeyringMissing", err)
	}
}

func TestEnrollTOTPRejectsForeignTenant(t *testing.T) {
	s := setupAuth(t)
	userID := registerUser(t, s, "t1", "alice")

	if _, _, err := s.EnrollTOTP(context.Background(), "t2", userID); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("foreign tenant enroll error = %v, want ErrUserNotFound", err)
	}
}

func TestActivateTOTP(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	secret, _, err := s.EnrollTOTP(ctx, "t1", userID)
	if err != nil {
		t.Fatalf("enroll: %v", err)
	}

	s.now = func() time.Time { return baseTime }
	code, err := twofa.GenerateCode(secret, baseTime)
	if err != nil {
		t.Fatalf("generate code: %v", err)
	}
	if err := s.ActivateTOTP(ctx, userID, code); err != nil {
		t.Fatalf("activate: %v", err)
	}

	var status int16
	var activatedAt *time.Time
	var lastStep *int64
	if err := s.store.pool.QueryRow(ctx,
		`SELECT status, activated_at, last_used_step FROM user_2fa WHERE user_id = $1`,
		userID).Scan(&status, &activatedAt, &lastStep); err != nil {
		t.Fatalf("query user_2fa: %v", err)
	}
	if status != 2 || activatedAt == nil || lastStep == nil {
		t.Fatalf("status/activated/last_step = %d/%v/%v, want 2/非空/非空", status, activatedAt, lastStep)
	}

	// The legacy column mirrors the active state so pre-003 login paths cannot
	// silently bypass 2FA.
	var enabled bool
	if err := s.store.pool.QueryRow(ctx,
		`SELECT totp_enabled FROM user_credentials WHERE user_id = $1`, userID).Scan(&enabled); err != nil {
		t.Fatalf("query credential: %v", err)
	}
	if !enabled {
		t.Fatal("user_credentials.totp_enabled must mirror an activated 2FA")
	}
}

func TestActivateTOTPRejectsWrongCode(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	secret, _, err := s.EnrollTOTP(ctx, "t1", userID)
	if err != nil {
		t.Fatalf("enroll: %v", err)
	}
	s.now = func() time.Time { return baseTime }
	code, _ := twofa.GenerateCode(secret, baseTime)
	wrong := "000000"
	if code == wrong {
		wrong = "111111"
	}
	if err := s.ActivateTOTP(ctx, userID, wrong); !errors.Is(err, Err2FAInvalidCode) {
		t.Fatalf("activate with wrong code error = %v, want Err2FAInvalidCode", err)
	}
	var status int16
	if err := s.store.pool.QueryRow(ctx,
		`SELECT status FROM user_2fa WHERE user_id = $1`, userID).Scan(&status); err != nil {
		t.Fatalf("query status: %v", err)
	}
	if status != 1 {
		t.Fatalf("status = %d, want still 1 after wrong code", status)
	}
}

func TestActivateTOTPWithoutEnrollment(t *testing.T) {
	s := setupAuth(t)
	userID := registerUser(t, s, "t1", "alice")
	if err := s.ActivateTOTP(context.Background(), userID, "123456"); !errors.Is(err, Err2FANotEnrolled) {
		t.Fatalf("activate without enrollment error = %v, want Err2FANotEnrolled", err)
	}
}

func TestEnrollAfterActivatedRejected(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	enrollAndActivate(t, s, "t1", userID)

	if _, _, err := s.EnrollTOTP(ctx, "t1", userID); !errors.Is(err, Err2FAAlreadyActive) {
		t.Fatalf("re-enroll while active error = %v, want Err2FAAlreadyActive", err)
	}
}

func TestLoginRequires2FAWhenActive(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	enrollAndActivate(t, s, "t1", userID)

	// Legacy login path must not issue tokens (would bypass 2FA).
	if _, _, err := s.Login(ctx, "t1", "alice", "Str0ng!Passw0rd"); !errors.Is(err, Err2FARequired) {
		t.Fatalf("legacy login with active 2FA error = %v, want Err2FARequired", err)
	}
	// New rotating-session login path is guarded the same way.
	if _, _, err := s.LoginWithSession(ctx, "t1", "alice", "Str0ng!Passw0rd"); !errors.Is(err, Err2FARequired) {
		t.Fatalf("LoginWithSession with active 2FA error = %v, want Err2FARequired", err)
	}
}

func TestLoginWithTOTP(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	secret := enrollAndActivate(t, s, "t1", userID)

	// Activation consumed the baseTime step; log in on the next step.
	loginTime := baseTime.Add(30 * time.Second)
	s.now = func() time.Time { return loginTime }
	code, err := twofa.GenerateCode(secret, loginTime)
	if err != nil {
		t.Fatalf("generate login code: %v", err)
	}
	access, refresh, err := s.LoginWithTOTP(ctx, "t1", "alice", "Str0ng!Passw0rd", code)
	if err != nil {
		t.Fatalf("login with totp: %v", err)
	}
	if access == "" || refresh == "" {
		t.Fatal("login with totp must issue non-empty tokens")
	}
	gotUser, err := s.ValidateAccessToken(ctx, access)
	if err != nil || gotUser != userID {
		t.Fatalf("validate access = %q, %v; want %q", gotUser, err, userID)
	}

	// Replaying the same code must be rejected (step already consumed).
	if _, _, err := s.LoginWithTOTP(ctx, "t1", "alice", "Str0ng!Passw0rd", code); !errors.Is(err, Err2FAInvalidCode) {
		t.Fatalf("replayed totp login error = %v, want Err2FAInvalidCode", err)
	}
}

func TestLoginWithTOTPRejectsWrongCode(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	secret := enrollAndActivate(t, s, "t1", userID)

	loginTime := baseTime.Add(30 * time.Second)
	s.now = func() time.Time { return loginTime }
	valid, _ := twofa.GenerateCode(secret, loginTime)
	wrong := "000000"
	if valid == wrong {
		wrong = "111111"
	}
	if _, _, err := s.LoginWithTOTP(ctx, "t1", "alice", "Str0ng!Passw0rd", wrong); !errors.Is(err, Err2FAInvalidCode) {
		t.Fatalf("wrong totp code error = %v, want Err2FAInvalidCode", err)
	}
}

func TestLoginWithTOTPFailuresLockAccount(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	secret := enrollAndActivate(t, s, "t1", userID)
	loginTime := baseTime.Add(30 * time.Second)
	s.now = func() time.Time { return loginTime }
	valid, _ := twofa.GenerateCode(secret, loginTime)
	wrong := "000000"
	if valid == wrong {
		wrong = "111111"
	}
	for i := 0; i < 5; i++ {
		if _, _, err := s.LoginWithTOTP(ctx, "t1", "alice", "Str0ng!Passw0rd", wrong); !errors.Is(err, Err2FAInvalidCode) {
			t.Fatalf("attempt %d error = %v", i, err)
		}
	}
	var failures int
	var lockedUntil *time.Time
	if err := s.store.pool.QueryRow(ctx, `SELECT failed_attempts, locked_until FROM user_credentials WHERE user_id=$1`, userID).Scan(&failures, &lockedUntil); err != nil {
		t.Fatal(err)
	}
	if failures != 5 || lockedUntil == nil {
		t.Fatalf("after TOTP failures: attempts=%d locked_until=%v", failures, lockedUntil)
	}
	s.now = time.Now
	if _, _, err := s.LoginWithTOTP(ctx, "t1", "alice", "Str0ng!Passw0rd", valid); !errors.Is(err, ErrAccountLocked) {
		t.Fatalf("locked login error = %v, want ErrAccountLocked", err)
	}
}

func TestLoginWithTOTPRejectsBadPassword(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	secret := enrollAndActivate(t, s, "t1", userID)

	loginTime := baseTime.Add(30 * time.Second)
	s.now = func() time.Time { return loginTime }
	code, _ := twofa.GenerateCode(secret, loginTime)
	if _, _, err := s.LoginWithTOTP(ctx, "t1", "alice", "wrong-password", code); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("bad password error = %v, want ErrInvalidCredentials", err)
	}
}

func TestLoginWithTOTPWithoutEnrollment(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	registerUser(t, s, "t1", "alice")
	if _, _, err := s.LoginWithTOTP(ctx, "t1", "alice", "Str0ng!Passw0rd", "123456"); !errors.Is(err, Err2FANotEnrolled) {
		t.Fatalf("totp login without enrollment error = %v, want Err2FANotEnrolled", err)
	}
}

func TestVerifyTOTPStepUpConsumesCodeAndCountsReplayFailure(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	secret := enrollAndActivate(t, s, "t1", userID)

	stepUpTime := baseTime.Add(30 * time.Second)
	s.now = func() time.Time { return stepUpTime }
	code, err := twofa.GenerateCode(secret, stepUpTime)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.VerifyTOTPStepUp(ctx, userID, code); err != nil {
		t.Fatalf("verify step-up code: %v", err)
	}
	if err := s.VerifyTOTPStepUp(ctx, userID, code); !errors.Is(err, Err2FAInvalidCode) {
		t.Fatalf("replayed step-up code error = %v, want Err2FAInvalidCode", err)
	}
	var failures int
	if err := s.store.pool.QueryRow(ctx, `SELECT failed_attempts FROM user_credentials WHERE user_id=$1`, userID).Scan(&failures); err != nil {
		t.Fatal(err)
	}
	if failures != 1 {
		t.Fatalf("failed_attempts after replay = %d, want 1", failures)
	}
}

func TestVerifyTOTPStepUpFailuresUseExistingLockout(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	secret := enrollAndActivate(t, s, "t1", userID)

	for i := 0; i < 5; i++ {
		if err := s.VerifyTOTPStepUp(ctx, userID, ""); !errors.Is(err, Err2FARequired) {
			t.Fatalf("attempt %d error = %v, want Err2FARequired", i, err)
		}
	}
	var failures int
	var lockedUntil *time.Time
	if err := s.store.pool.QueryRow(ctx, `SELECT failed_attempts, locked_until FROM user_credentials WHERE user_id=$1`, userID).Scan(&failures, &lockedUntil); err != nil {
		t.Fatal(err)
	}
	if failures != 5 || lockedUntil == nil {
		t.Fatalf("after step-up failures: attempts=%d locked_until=%v", failures, lockedUntil)
	}
	stepUpTime := baseTime.Add(30 * time.Second)
	s.now = func() time.Time { return stepUpTime }
	valid, err := twofa.GenerateCode(secret, stepUpTime)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.VerifyTOTPStepUp(ctx, userID, valid); !errors.Is(err, ErrAccountLocked) {
		t.Fatalf("locked step-up error = %v, want ErrAccountLocked", err)
	}
}
