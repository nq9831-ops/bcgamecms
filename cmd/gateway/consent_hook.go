package main

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"bcgame/internal/auth"
	"bcgame/internal/cms"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	envAuthConsentRequired  = "AUTH_CONSENT_REQUIRED"
	envCMSConsentRequired   = "CMS_CONSENT_REQUIRED"
	envCMSDatabaseURL       = "CMS_DATABASE_URL"
	envCMSSchema            = "CMS_SCHEMA"
	defaultCMSConsentSchema = "cms"
)

// attachRegistrationConsent injects the opt-in CMS consent gate into auth.
// AUTH_CONSENT_REQUIRED defaults to false and returns a no-op closer, so every
// existing deployment keeps the pre-hook registration behaviour. The returned
// closer is always non-nil and must be attached to the gateway's closers.
func attachRegistrationConsent(svc *auth.Service, getenv func(string) string, logger *slog.Logger) (func(), error) {
	noOp := func() {}
	enabled, err := optionalBool(getenv, envAuthConsentRequired, false)
	if err != nil || !enabled {
		return noOp, err
	}
	cmsRequired, err := optionalBool(getenv, envCMSConsentRequired, true)
	if err != nil {
		return noOp, err
	}
	pool, err := pgxpool.New(context.Background(), consentCMSDSN(getenv))
	if err != nil {
		return noOp, fmt.Errorf("gateway: cms consent pool: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return noOp, fmt.Errorf("gateway: cms consent pool: %w", err)
	}
	schema := consentPoolSchema(pool)
	store, err := cms.NewStore(pool, cms.Config{Schema: schema, ConsentRequired: cmsRequired})
	if err != nil {
		pool.Close()
		return noOp, fmt.Errorf("gateway: cms consent store: %w", err)
	}
	svc.WithRegistrationConsentChecker(func(ctx context.Context, tenantID string, proof auth.ConsentProof) error {
		locale := strings.TrimSpace(proof.Locale)
		if locale == "" {
			locale = cms.DefaultConfig().FallbackLocale
		}
		return store.CheckRegistrationConsent(ctx, tenantID, locale, proof.DocID, proof.Version)
	})
	if logger != nil {
		logger.Info("gateway: registration consent gate enabled",
			"switch", envAuthConsentRequired,
			"cms_consent_required", cmsRequired,
			"schema", schema)
	}
	return pool.Close, nil
}

// optionalBool reads a boolean env var; blank means the supplied default.
func optionalBool(getenv func(string) string, key string, fallback bool) (bool, error) {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("gateway: %s must be a boolean", key)
	}
	return value, nil
}

// consentCMSDSN keeps the gate usable with a dedicated CMS pool while
// defaulting to the shared test DSN plus an explicit cms search_path.
func consentCMSDSN(getenv func(string) string) string {
	dsn := strings.TrimSpace(getenv(envCMSDatabaseURL))
	if dsn == "" {
		dsn = strings.TrimSpace(getenv("TEST_DATABASE_URL"))
	}
	if dsn == "" {
		dsn = defaultLedgerDSN
	}
	if strings.Contains(dsn, "search_path=") {
		return dsn
	}
	separator := "?"
	if strings.Contains(dsn, "?") {
		separator = "&"
	}
	schema := strings.TrimSpace(getenv(envCMSSchema))
	if schema == "" {
		schema = defaultCMSConsentSchema
	}
	return dsn + separator + "search_path=" + schema
}

// consentPoolSchema mirrors the CMS store's schema from the pool search_path.
func consentPoolSchema(pool *pgxpool.Pool) string {
	searchPath := strings.TrimSpace(pool.Config().ConnConfig.RuntimeParams["search_path"])
	schema, _, _ := strings.Cut(searchPath, ",")
	if schema = strings.TrimSpace(schema); schema != "" {
		return schema
	}
	return defaultCMSConsentSchema
}
