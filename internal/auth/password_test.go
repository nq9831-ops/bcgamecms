package auth

import "testing"

func TestHashAndVerifyPassword(t *testing.T) {
	hash, err := HashPassword("Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if !VerifyPassword(hash, "Str0ng!Passw0rd") {
		t.Fatal("correct password must verify")
	}
	if VerifyPassword(hash, "wrong-password") {
		t.Fatal("wrong password must not verify")
	}
}

func TestValidatePasswordPolicy(t *testing.T) {
	if err := ValidatePasswordPolicy("abcdefgh"); err == nil {
		t.Fatal("weak lowercase-only password must be rejected")
	}
	if err := ValidatePasswordPolicy("Ab1"); err == nil {
		t.Fatal("too-short password must be rejected")
	}
	if err := ValidatePasswordPolicy("Abcdefgh1234"); err != nil {
		t.Fatalf("strong password rejected: %v", err)
	}
}
