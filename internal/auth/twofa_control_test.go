package auth

import (
	"context"
	"errors"
	"testing"
	"time"

	"bcgame/internal/twofa"
)

func TestGet2FAStatus(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")

	enabled, err := s.store.Get2FAStatus(ctx, "t1", userID)
	if err != nil || enabled {
		t.Fatalf("new user status = %v, %v; want false, nil", enabled, err)
	}
	if _, _, err := s.EnrollTOTP(ctx, "t1", userID); err != nil {
		t.Fatalf("enroll: %v", err)
	}
	enabled, err = s.store.Get2FAStatus(ctx, "t1", userID)
	if err != nil || enabled {
		t.Fatalf("pending status = %v, %v; want false, nil", enabled, err)
	}
	enrollAndActivate(t, s, "t1", userID)
	enabled, err = s.store.Get2FAStatus(ctx, "t1", userID)
	if err != nil || !enabled {
		t.Fatalf("active status = %v, %v; want true, nil", enabled, err)
	}
	if _, err := s.store.Get2FAStatus(ctx, "t2", userID); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("foreign tenant status error = %v, want ErrUserNotFound", err)
	}
}

func TestDisableTOTP(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	secret := enrollAndActivate(t, s, "t1", userID)
	code, err := twofa.GenerateCode(secret, time.Now())
	if err != nil {
		t.Fatalf("generate code: %v", err)
	}

	if err := s.store.DisableTOTP(ctx, "t1", userID, code); err != nil {
		t.Fatalf("disable: %v", err)
	}
	enabled, err := s.store.Get2FAStatus(ctx, "t1", userID)
	if err != nil || enabled {
		t.Fatalf("disabled status = %v, %v; want false, nil", enabled, err)
	}
	var status int16
	var mirrored bool
	if err := s.store.pool.QueryRow(ctx, `
		SELECT f.status, c.totp_enabled
		FROM user_2fa f JOIN user_credentials c ON c.user_id = f.user_id
		WHERE f.user_id = $1`, userID).Scan(&status, &mirrored); err != nil {
		t.Fatalf("query disabled state: %v", err)
	}
	if status != 3 || mirrored {
		t.Fatalf("disabled state = status %d, mirrored %v; want 3, false", status, mirrored)
	}
}

func TestDisableTOTPRejectsWrongCode(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	secret := enrollAndActivate(t, s, "t1", userID)
	valid, err := twofa.GenerateCode(secret, time.Now())
	if err != nil {
		t.Fatalf("generate code: %v", err)
	}
	wrong := "000000"
	if valid == wrong {
		wrong = "111111"
	}
	if err := s.store.DisableTOTP(ctx, "t1", userID, wrong); !errors.Is(err, ErrInvalidTOTP) {
		t.Fatalf("wrong code error = %v, want ErrInvalidTOTP", err)
	}
	enabled, err := s.store.Get2FAStatus(ctx, "t1", userID)
	if err != nil || !enabled {
		t.Fatalf("status after wrong code = %v, %v; want true, nil", enabled, err)
	}
}

func TestDisableTOTPRejectsReplay(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	secret := enrollAndActivate(t, s, "t1", userID)
	now := time.Now()
	s.now = func() time.Time { return now }
	code, err := twofa.GenerateCode(secret, now)
	if err != nil {
		t.Fatalf("generate code: %v", err)
	}
	if _, _, err := s.LoginWithTOTP(ctx, "t1", "alice", "Str0ng!Passw0rd", code); err != nil {
		t.Fatalf("consume code through login: %v", err)
	}
	if err := s.store.DisableTOTP(ctx, "t1", userID, code); !errors.Is(err, ErrInvalidTOTP) {
		t.Fatalf("replayed code error = %v, want ErrInvalidTOTP", err)
	}
}
