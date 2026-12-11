package auth

import (
	"context"
	"errors"
	"testing"
)

func TestRegisterWithConsentOptIn(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	proof := ConsentProof{DocID: "doc-1", Version: "v1", Locale: "en-US"}

	// Without a checker, the additive method behaves exactly like Register.
	if _, err := s.RegisterWithConsent(ctx, "t1", "consent_off", "Str0ng!Passw0rd", proof); err != nil {
		t.Fatalf("register without checker: %v", err)
	}

	reject := errors.New("consent required")
	s.WithRegistrationConsentChecker(func(_ context.Context, _ string, got ConsentProof) error {
		if got != proof {
			t.Fatalf("checker proof = %+v, want %+v", got, proof)
		}
		return reject
	})
	if _, err := s.RegisterWithConsent(ctx, "t1", "consent_reject", "Str0ng!Passw0rd", proof); !errors.Is(err, ErrRegistrationConsent) {
		t.Fatalf("rejected consent err = %v, want ErrRegistrationConsent", err)
	}
	if _, err := s.store.GetCredential(ctx, "t1", "consent_reject"); err == nil {
		t.Fatal("rejected registration must not create a credential")
	}
	if _, err := s.RegisterWithIdempotencyAndConsent(ctx, "t1", "consent_idem_reject", "Str0ng!Passw0rd", "consent-reject-key", proof); !errors.Is(err, ErrRegistrationConsent) {
		t.Fatalf("rejected idempotent consent err = %v, want ErrRegistrationConsent", err)
	}

	// The legacy methods stay on the unchanged path even with a checker set.
	if _, err := s.Register(ctx, "t1", "consent_legacy", "Str0ng!Passw0rd"); err != nil {
		t.Fatalf("legacy register with checker: %v", err)
	}

	s.WithRegistrationConsentChecker(nil)
	if _, err := s.RegisterWithConsent(ctx, "t1", "consent_ok", "Str0ng!Passw0rd", ConsentProof{}); err != nil {
		t.Fatalf("register with checker disabled: %v", err)
	}
}
