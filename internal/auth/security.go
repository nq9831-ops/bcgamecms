package auth

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"bcgame/internal/twofa"

	"github.com/jackc/pgx/v5"
)

// totpIssuer labels the otpauth URI shown to authenticator apps.
const totpIssuer = "bcgame"

// 2FA enrollment status values (10 号 AUTH-022).
const (
	totpStatusPending int16 = 1
	totpStatusActive  int16 = 2
)

type totpState struct {
	secretEnc    string
	status       int16
	lastUsedStep *int64
}

// EnrollTOTP creates (or restarts, while still pending) a TOTP enrollment and
// returns the base32 secret plus the otpauth URI for the authenticator app.
// The secret is stored only as cryptox ciphertext.
func (s *Service) EnrollTOTP(ctx context.Context, tenantID, userID string) (secret, otpauthURI string, err error) {
	if s.keys == nil {
		return "", "", ErrKeyringMissing
	}
	exists, err := s.store.UserExists(ctx, tenantID, userID)
	if err != nil {
		return "", "", err
	}
	if !exists {
		return "", "", ErrUserNotFound
	}
	secret, err = twofa.GenerateSecret()
	if err != nil {
		return "", "", err
	}
	enc, err := s.keys.EncryptString(secret)
	if err != nil {
		return "", "", fmt.Errorf("auth: encrypt totp secret: %w", err)
	}
	ok, err := s.store.UpsertTOTPEnrollment(ctx, userID, enc)
	if err != nil {
		return "", "", err
	}
	if !ok {
		return "", "", Err2FAAlreadyActive
	}
	return secret, twofa.ProvisioningURI(totpIssuer, userID, secret), nil
}

// ActivateTOTP confirms the first valid code and flips the enrollment to
// active. The consumed time step is recorded to reject replays.
func (s *Service) ActivateTOTP(ctx context.Context, userID, code string) error {
	if s.keys == nil {
		return ErrKeyringMissing
	}
	state, err := s.store.GetTOTP(ctx, userID)
	if err != nil {
		return err
	}
	if state.status == totpStatusActive {
		return Err2FAAlreadyActive
	}
	secret, err := s.keys.DecryptString(state.secretEnc)
	if err != nil {
		return fmt.Errorf("auth: decrypt totp secret: %w", err)
	}
	step, ok := twofa.VerifyUnused(secret, code, s.now(), lastStep(state.lastUsedStep))
	if !ok {
		return Err2FAInvalidCode
	}
	activated, err := s.store.ActivateTOTP(ctx, userID, state.secretEnc, step)
	if err != nil {
		return err
	}
	if !activated {
		return Err2FAInvalidCode
	}
	return nil
}

// LoginWithTOTP completes the 2FA login challenge: password first, then a
// single-use TOTP code, then a fresh rotating session.
func (s *Service) LoginWithTOTP(ctx context.Context, tenantID, username, password, code string) (accessToken, refreshToken string, err error) {
	cred, err := s.authenticate(ctx, tenantID, username, password)
	if err != nil {
		return "", "", err
	}
	if s.keys == nil {
		return "", "", ErrKeyringMissing
	}
	state, err := s.store.GetTOTP(ctx, cred.userID)
	if err != nil {
		return "", "", err
	}
	if state.status != totpStatusActive {
		return "", "", Err2FANotEnrolled
	}
	secret, err := s.keys.DecryptString(state.secretEnc)
	if err != nil {
		return "", "", fmt.Errorf("auth: decrypt totp secret: %w", err)
	}
	step, ok := twofa.VerifyUnused(secret, code, s.now(), lastStep(state.lastUsedStep))
	if !ok {
		_ = s.store.RecordLoginFailure(ctx, cred.userID)
		return "", "", Err2FAInvalidCode
	}
	consumed, err := s.store.ConsumeTOTPStep(ctx, cred.userID, step)
	if err != nil {
		return "", "", err
	}
	if !consumed {
		_ = s.store.RecordLoginFailure(ctx, cred.userID)
		return "", "", Err2FAInvalidCode
	}
	if err := s.store.ClearLoginFailures(ctx, cred.userID); err != nil {
		return "", "", err
	}
	return s.issueTokens(ctx, s.store.pool, cred.userID, "", nil)
}

// VerifyTOTPStepUp verifies and consumes one unused TOTP code for a sensitive
// operation. Failed attempts use the same lockout counter as login; the
// conditional database consume makes concurrent uses of one code single-use.
func (s *Service) VerifyTOTPStepUp(ctx context.Context, userID, code string) error {
	if s.keys == nil {
		return ErrKeyringMissing
	}
	lockedUntil, err := s.store.LoginLockedUntil(ctx, userID)
	if err != nil {
		return err
	}
	if lockedUntil != nil && lockedUntil.After(s.now()) {
		return ErrAccountLocked
	}
	if strings.TrimSpace(code) == "" {
		_ = s.store.RecordLoginFailure(ctx, userID)
		return Err2FARequired
	}
	state, err := s.store.GetTOTP(ctx, userID)
	if err != nil {
		return err
	}
	if state.status != totpStatusActive {
		return Err2FANotEnrolled
	}
	secret, err := s.keys.DecryptString(state.secretEnc)
	if err != nil {
		return fmt.Errorf("auth: decrypt totp secret: %w", err)
	}
	step, ok := twofa.VerifyUnused(secret, code, s.now(), lastStep(state.lastUsedStep))
	if !ok {
		_ = s.store.RecordLoginFailure(ctx, userID)
		return Err2FAInvalidCode
	}
	consumed, err := s.store.ConsumeTOTPStep(ctx, userID, step)
	if err != nil {
		return err
	}
	if !consumed {
		_ = s.store.RecordLoginFailure(ctx, userID)
		return Err2FAInvalidCode
	}
	return s.store.ClearLoginFailures(ctx, userID)
}

func lastStep(step *int64) int64 {
	if step == nil {
		return math.MinInt64
	}
	return *step
}

// Get2FAStatus reports whether the user's tenant-scoped TOTP enrollment is active.
func (s *Store) Get2FAStatus(ctx context.Context, tenantID, userID string) (bool, error) {
	exists, err := s.UserExists(ctx, tenantID, userID)
	if err != nil {
		return false, err
	}
	if !exists {
		return false, ErrUserNotFound
	}
	var enabled bool
	err = s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM `+s.table("user_2fa")+` WHERE user_id = $1 AND status = 2
		)`, userID).Scan(&enabled)
	if err != nil {
		return false, fmt.Errorf("auth: get 2fa status: %w", err)
	}
	return enabled, nil
}

// DisableTOTP verifies an unused code and disables the active enrollment.
func (s *Store) DisableTOTP(ctx context.Context, tenantID, userID, code string) error {
	if s.keys == nil {
		return ErrKeyringMissing
	}
	exists, err := s.UserExists(ctx, tenantID, userID)
	if err != nil {
		return err
	}
	if !exists {
		return ErrUserNotFound
	}
	state, err := s.GetTOTP(ctx, userID)
	if err != nil {
		return err
	}
	if state.status != totpStatusActive {
		return Err2FANotEnrolled
	}
	secret, err := s.keys.DecryptString(state.secretEnc)
	if err != nil {
		return fmt.Errorf("auth: decrypt totp secret: %w", err)
	}
	step, ok := twofa.VerifyUnused(secret, code, s.now(), lastStep(state.lastUsedStep))
	if !ok {
		return ErrInvalidTOTP
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("auth: begin: %w", err)
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE `+s.table("user_2fa")+`
		SET status = 3, last_used_step = $2, updated_at = now()
		WHERE user_id = $1 AND status = 2 AND (last_used_step IS NULL OR last_used_step < $2)`,
		userID, step)
	if err != nil {
		return fmt.Errorf("auth: disable 2fa: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrInvalidTOTP
	}
	if _, err := tx.Exec(ctx, `
		UPDATE `+s.table("user_credentials")+`
		SET totp_enabled = false, totp_secret_enc = NULL, updated_at = now()
		WHERE user_id = $1`, userID); err != nil {
		return fmt.Errorf("auth: clear 2fa mirror: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("auth: commit: %w", err)
	}
	return nil
}

// UserExists reports whether the user belongs to the tenant.
func (s *Store) UserExists(ctx context.Context, tenantID, userID string) (bool, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM `+s.table("users")+` WHERE id = $1 AND tenant_id = $2)`,
		userID, tenantID).Scan(&exists); err != nil {
		return false, fmt.Errorf("auth: user exists: %w", err)
	}
	return exists, nil
}

// TOTPEnabled reads the mirrored flag on user_credentials, the only column a
// pre-003 schema is guaranteed to have (001_init.sql).
func (s *Store) TOTPEnabled(ctx context.Context, userID string) (bool, error) {
	var enabled bool
	err := s.pool.QueryRow(ctx,
		`SELECT totp_enabled FROM user_credentials WHERE user_id = $1`, userID).Scan(&enabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("auth: totp enabled: %w", err)
	}
	return enabled, nil
}

// UpsertTOTPEnrollment stores a pending enrollment; replacing an already
// active one is refused so 2FA cannot be silently re-keyed.
func (s *Store) UpsertTOTPEnrollment(ctx context.Context, userID, secretEnc string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO user_2fa (user_id, secret_enc, status) VALUES ($1, $2, 1)
		ON CONFLICT (user_id) DO UPDATE
			SET secret_enc = EXCLUDED.secret_enc, status = 1, activated_at = NULL,
			    last_used_step = NULL, updated_at = now()
			WHERE user_2fa.status = 1`,
		userID, secretEnc)
	if err != nil {
		return false, fmt.Errorf("auth: upsert 2fa: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// GetTOTP loads the enrollment; a missing row returns Err2FANotEnrolled.
func (s *Store) GetTOTP(ctx context.Context, userID string) (totpState, error) {
	var state totpState
	err := s.pool.QueryRow(ctx,
		`SELECT secret_enc, status, last_used_step FROM `+s.table("user_2fa")+` WHERE user_id = $1`,
		userID).Scan(&state.secretEnc, &state.status, &state.lastUsedStep)
	if errors.Is(err, pgx.ErrNoRows) {
		return totpState{}, Err2FANotEnrolled
	}
	if err != nil {
		return totpState{}, fmt.Errorf("auth: get 2fa: %w", err)
	}
	return state, nil
}

// ActivateTOTP flips a pending enrollment to active and mirrors the flag onto
// user_credentials so legacy login paths cannot bypass 2FA. The conditional
// update makes activation single-use even under concurrent requests.
func (s *Store) ActivateTOTP(ctx context.Context, userID, secretEnc string, step int64) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("auth: begin: %w", err)
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `
		UPDATE user_2fa
		SET status = 2, activated_at = now(), last_used_step = $2, updated_at = now()
		WHERE user_id = $1 AND status = 1 AND (last_used_step IS NULL OR last_used_step < $2)`,
		userID, step)
	if err != nil {
		return false, fmt.Errorf("auth: activate 2fa: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE user_credentials SET totp_enabled = true, totp_secret_enc = $2, updated_at = now()
		WHERE user_id = $1`,
		userID, []byte(secretEnc)); err != nil {
		return false, fmt.Errorf("auth: mirror 2fa flag: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("auth: commit: %w", err)
	}
	return true, nil
}

// ConsumeTOTPStep records the verified step; false means a concurrent request
// already consumed it (replay).
func (s *Store) ConsumeTOTPStep(ctx context.Context, userID string, step int64) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE user_2fa SET last_used_step = $2, updated_at = now()
		WHERE user_id = $1 AND status = 2 AND (last_used_step IS NULL OR last_used_step < $2)`,
		userID, step)
	if err != nil {
		return false, fmt.Errorf("auth: consume totp step: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}
