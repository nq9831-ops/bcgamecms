package twofa

import (
	"strings"
	"testing"
	"time"
)

// rfcSecret is the ASCII key "12345678901234567890" from RFC 6238 Appendix B.
const rfcSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"

func TestGenerateCodeRFC6238Vectors(t *testing.T) {
	// RFC 6238 vectors truncated to 6 digits (SHA1, 30s, T0=0).
	vectors := []struct {
		unix int64
		want string
	}{
		{59, "287082"},
		{1111111109, "081804"},
		{1111111111, "050471"},
		{1234567890, "005924"},
		{2000000000, "279037"},
		{20000000000, "353130"},
	}
	for _, v := range vectors {
		got, err := GenerateCode(rfcSecret, time.Unix(v.unix, 0).UTC())
		if err != nil {
			t.Fatalf("GenerateCode(%d): %v", v.unix, err)
		}
		if got != v.want {
			t.Fatalf("GenerateCode(%d) = %s, want %s", v.unix, got, v.want)
		}
		if len(got) != 6 {
			t.Fatalf("code %q must be 6 digits", got)
		}
	}
}

func TestVerifyAcceptsPlusMinusOneStep(t *testing.T) {
	at := time.Unix(1111111111, 0).UTC()
	code, err := GenerateCode(rfcSecret, at)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	for _, offset := range []time.Duration{-30 * time.Second, 0, 30 * time.Second} {
		if _, ok := Verify(rfcSecret, code, at.Add(offset)); !ok {
			t.Fatalf("code generated at T must verify at T%+v (±1 step window)", offset)
		}
	}
	// Two steps away is outside the window.
	if _, ok := Verify(rfcSecret, code, at.Add(60*time.Second)); ok {
		t.Fatal("code must not verify two steps away")
	}
	if _, ok := Verify(rfcSecret, code, at.Add(-60*time.Second)); ok {
		t.Fatal("code must not verify two steps in the past")
	}
}

func TestVerifyRejectsWrongCode(t *testing.T) {
	at := time.Unix(59, 0).UTC()
	if _, ok := Verify(rfcSecret, "287083", at); ok {
		t.Fatal("wrong code must be rejected")
	}
	if _, ok := Verify(rfcSecret, "2870", at); ok {
		t.Fatal("short code must be rejected")
	}
	if _, ok := Verify(rfcSecret, "abcdef", at); ok {
		t.Fatal("non-numeric code must be rejected")
	}
}

func TestVerifyUnusedRejectsReplay(t *testing.T) {
	at := time.Unix(1111111109, 0).UTC()
	code, err := GenerateCode(rfcSecret, at)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	step, ok := VerifyUnused(rfcSecret, code, at, 0)
	if !ok {
		t.Fatal("first use must verify")
	}
	// Same code, same step window: replay is rejected once the step is consumed.
	if _, ok := VerifyUnused(rfcSecret, code, at, step); ok {
		t.Fatal("replayed code must be rejected")
	}
	// A code from a later step still verifies.
	later, err := GenerateCode(rfcSecret, at.Add(30*time.Second))
	if err != nil {
		t.Fatalf("generate later: %v", err)
	}
	if _, ok := VerifyUnused(rfcSecret, later, at.Add(30*time.Second), step); !ok {
		t.Fatal("next-step code must verify after previous step was consumed")
	}
}

func TestGenerateSecret(t *testing.T) {
	seen := make(map[string]bool)
	for i := 0; i < 20; i++ {
		secret, err := GenerateSecret()
		if err != nil {
			t.Fatalf("GenerateSecret: %v", err)
		}
		if len(secret) != 32 {
			t.Fatalf("secret %q length = %d, want 32 base32 chars (160 bits)", secret, len(secret))
		}
		if strings.ContainsAny(secret, "=0189") {
			t.Fatalf("secret %q must be unpadded base32 without ambiguous values", secret)
		}
		if seen[secret] {
			t.Fatalf("secret %q repeated", secret)
		}
		seen[secret] = true
		// Generated secrets must round-trip through the code functions.
		if _, err := GenerateCode(secret, time.Unix(59, 0)); err != nil {
			t.Fatalf("generated secret unusable: %v", err)
		}
	}
}

func TestProvisioningURI(t *testing.T) {
	uri := ProvisioningURI("bcgame", "user-01", rfcSecret)
	for _, want := range []string{
		"otpauth://totp/",
		"bcgame",
		"user-01",
		"secret=" + rfcSecret,
		"issuer=bcgame",
		"algorithm=SHA1",
		"digits=6",
		"period=30",
	} {
		if !strings.Contains(uri, want) {
			t.Fatalf("URI %q missing %q", uri, want)
		}
	}
}

func TestGenerateCodeRejectsInvalidSecret(t *testing.T) {
	if _, err := GenerateCode("not-base32!!", time.Unix(59, 0)); err == nil {
		t.Fatal("invalid secret must return an error")
	}
	if _, err := GenerateCode("", time.Unix(59, 0)); err == nil {
		t.Fatal("empty secret must return an error")
	}
}
