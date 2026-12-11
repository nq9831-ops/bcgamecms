package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"bcgame/internal/auth"
)

func TestRegistrationConsentOptIn(t *testing.T) {
	env := newTestEnv(t, testConfig())
	const password = "Str0ng!Passw0rd"

	// Default: no checker injected, a registration without consent is unchanged.
	plain := env.request(t, http.MethodPost, "/v1/auth/register", map[string]any{
		"username": "gwconsent_off", "password": password,
	}, "", nil)
	if plain.Code != http.StatusCreated {
		t.Fatalf("default register status = %d body=%s", plain.Code, plain.Body.String())
	}

	env.server.auth.WithRegistrationConsentChecker(func(context.Context, string, auth.ConsentProof) error {
		return errors.New("cms: consent required")
	})
	missing := env.request(t, http.MethodPost, "/v1/auth/register", map[string]any{
		"username": "gwconsent_missing", "password": password,
	}, "", nil)
	if missing.Code != http.StatusUnprocessableEntity {
		t.Fatalf("missing consent status = %d body=%s", missing.Code, missing.Body.String())
	}
	if code, _, _ := decodeError(t, missing); code != "CONSENT_REQUIRED" {
		t.Fatalf("missing consent code = %q, want CONSENT_REQUIRED", code)
	}
	var users int
	if err := env.authPool.QueryRow(env.ctx, `SELECT count(*) FROM users WHERE username='gwconsent_missing'`).Scan(&users); err != nil {
		t.Fatal(err)
	}
	if users != 0 {
		t.Fatalf("rejected registration created %d users", users)
	}

	var got auth.ConsentProof
	env.server.auth.WithRegistrationConsentChecker(func(_ context.Context, tenantID string, proof auth.ConsentProof) error {
		if tenantID != "t1" {
			t.Fatalf("checker tenant = %q, want t1", tenantID)
		}
		got = proof
		return nil
	})
	accepted := env.request(t, http.MethodPost, "/v1/auth/register", map[string]any{
		"username": "gwconsent_ok", "password": password,
		"consent": map[string]string{"doc_id": "doc-1", "version": "v1", "locale": "en-US"},
	}, "", nil)
	if accepted.Code != http.StatusCreated {
		t.Fatalf("valid consent status = %d body=%s", accepted.Code, accepted.Body.String())
	}
	want := auth.ConsentProof{DocID: "doc-1", Version: "v1", Locale: "en-US"}
	if got != want {
		t.Fatalf("checker proof = %+v, want %+v", got, want)
	}
}

func TestRegistrationConsentHashStableWithoutProof(t *testing.T) {
	payload := credentials{TenantID: "t1", Username: "hash_user", Password: "Str0ng!Passw0rd", OTPCode: "123456"}
	legacy, err := json.Marshal(struct {
		TenantID string `json:"tenant_id"`
		Username string `json:"username"`
		Password string `json:"password"`
		OTPCode  string `json:"otp_code"`
	}{payload.TenantID, payload.Username, payload.Password, payload.OTPCode})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(legacy)
	plain, err := registrationRequestHash("t1", payload)
	if err != nil {
		t.Fatal(err)
	}
	if plain != hex.EncodeToString(sum[:]) {
		t.Fatal("empty consent changed the legacy request hash")
	}
	payload.Consent = &auth.ConsentProof{DocID: "doc-1", Version: "v1"}
	withProof, err := registrationRequestHash("t1", payload)
	if err != nil {
		t.Fatal(err)
	}
	if withProof == plain {
		t.Fatal("consent proof must be part of the idempotency request hash")
	}
}
