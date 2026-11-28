package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestMaskContact(t *testing.T) {
	phone, email := MaskContact("13800138000", "alice@example.com")
	if phone != "138******00" || email != "a***@example.com" {
		t.Fatalf("masked = %q, %q; want 138******00, a***@example.com", phone, email)
	}
	phone, email = MaskContact("12345", "a@example.com")
	if phone != "*****" || email != "a***@example.com" {
		t.Fatalf("short masked = %q, %q; want *****, a***@example.com", phone, email)
	}
	phone, email = MaskContact("", "")
	if phone != "" || email != "" {
		t.Fatalf("empty masked = %q, %q; want empty", phone, email)
	}
}

func TestGetMaskedContact(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	if err := s.SetContact(ctx, userID, "13800138000", "alice@example.com"); err != nil {
		t.Fatalf("set contact: %v", err)
	}
	phone, email, err := s.store.GetMaskedContact(ctx, userID)
	if err != nil {
		t.Fatalf("get masked contact: %v", err)
	}
	if phone != "138******00" || email != "a***@example.com" {
		t.Fatalf("masked contact = %q, %q", phone, email)
	}
	if strings.Contains(phone, "13800138000") || strings.Contains(email, "alice@") {
		t.Fatal("masked contact leaked plaintext")
	}
	if _, _, err := s.store.GetMaskedContact(ctx, "missing"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("missing user error = %v, want ErrUserNotFound", err)
	}
}
