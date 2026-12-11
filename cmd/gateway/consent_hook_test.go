package main

import (
	"context"
	"errors"
	"testing"

	"bcgame/internal/auth"
)

func consentTestEnv(schema string, enabled bool) func(string) string {
	env := map[string]string{
		envCMSConsentRequired: "true",
		envCMSDatabaseURL:     "",
		envCMSSchema:          schema,
		"TEST_DATABASE_URL":   wiringBaseDSN(),
	}
	if enabled {
		env[envAuthConsentRequired] = "true"
	}
	return func(key string) string { return env[key] }
}

func TestRegistrationConsentHookOptIn(t *testing.T) {
	ctx := context.Background()
	authPool := wiringPool(t, "gwcmd_consent_auth")
	resetWiringSchema(t, authPool, "gwcmd_consent_auth")
	applyWiringMigration(t, authPool, "../../db/auth/migrations/001_init.sql")

	cmsPool := wiringPool(t, "gwcmd_consent_cms")
	resetWiringSchema(t, cmsPool, "gwcmd_consent_cms")
	applyWiringMigration(t, cmsPool, "../../db/cms/migrations/001_init.sql")
	if _, err := cmsPool.Exec(ctx, `INSERT INTO legal_documents
		(id, tenant_id, kind, locale, version, body_md, effective_at)
		VALUES ('doc-1', 't1', 'terms', 'en-US', 'v1', 'terms', now() - interval '1 hour')`); err != nil {
		t.Fatalf("seed legal document: %v", err)
	}

	svc := auth.NewService(auth.NewStore(authPool))
	closeConsent, err := attachRegistrationConsent(svc, consentTestEnv("gwcmd_consent_cms", true), nil)
	if err != nil {
		t.Fatalf("attach registration consent: %v", err)
	}
	defer closeConsent()

	if _, err := svc.RegisterWithConsent(ctx, "t1", "consent_no_proof", "Str0ng!Passw0rd", auth.ConsentProof{}); !errors.Is(err, auth.ErrRegistrationConsent) {
		t.Fatalf("missing consent err = %v, want ErrRegistrationConsent", err)
	}
	if _, err := svc.RegisterWithConsent(ctx, "t1", "consent_bad_doc", "Str0ng!Passw0rd", auth.ConsentProof{DocID: "missing", Version: "v1"}); !errors.Is(err, auth.ErrRegistrationConsent) {
		t.Fatalf("invalid consent err = %v, want ErrRegistrationConsent", err)
	}
	if _, err := svc.RegisterWithConsent(ctx, "t1", "consent_ok", "Str0ng!Passw0rd", auth.ConsentProof{DocID: "doc-1", Version: "v1", Locale: "en-US"}); err != nil {
		t.Fatalf("valid consent registration: %v", err)
	}
	var users int
	if err := authPool.QueryRow(ctx, `SELECT count(*) FROM users WHERE username LIKE 'consent_%'`).Scan(&users); err != nil {
		t.Fatal(err)
	}
	if users != 1 {
		t.Fatalf("registration created %d users, want 1", users)
	}
}

func TestRegistrationConsentHookDisabledByDefault(t *testing.T) {
	ctx := context.Background()
	authPool := wiringPool(t, "gwcmd_consent_off_auth")
	resetWiringSchema(t, authPool, "gwcmd_consent_off_auth")
	applyWiringMigration(t, authPool, "../../db/auth/migrations/001_init.sql")

	svc := auth.NewService(auth.NewStore(authPool))
	closeConsent, err := attachRegistrationConsent(svc, consentTestEnv("gwcmd_consent_off_cms", false), nil)
	if err != nil {
		t.Fatalf("attach with switch off: %v", err)
	}
	defer closeConsent()

	if _, err := svc.RegisterWithConsent(ctx, "t1", "consent_off", "Str0ng!Passw0rd", auth.ConsentProof{}); err != nil {
		t.Fatalf("registration with switch off: %v", err)
	}
}
