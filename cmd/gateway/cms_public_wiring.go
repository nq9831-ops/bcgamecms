package main

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"bcgame/internal/cms"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// cmsPublicEnabledEnv is the opt-in switch for mounting the user-facing CMS
	// routes on the gateway authenticated chain. Default is off, so keeping the
	// roadmap §22 ruling (not exposed publicly until the identity review lands).
	cmsPublicEnabledEnv = "GATEWAY_CMS_PUBLIC_ENABLED"
	// cmsPublicSchemaEnv names the CMS schema the gateway should read from. An
	// empty value disables the feature even when the switch is on (fail-soft).
	cmsPublicSchemaEnv = "GATEWAY_CMS_SCHEMA"
	// cmsSigningKeyEnv matches the admin deployment key so signed media URLs
	// produced by either service are interchangeable.
	cmsSigningKeyEnv = "CMS_SIGNING_KEY"
)

// cmsPublicEnabled parses the opt-in switch. Missing or malformed values fail
// soft: the feature stays off and boot continues unchanged.
func cmsPublicEnabled(getenv func(string) string) bool {
	raw := strings.TrimSpace(getenv(cmsPublicEnabledEnv))
	if raw == "" {
		return false
	}
	on, err := strconv.ParseBool(raw)
	return err == nil && on
}

// cmsSchemaPool derives a pool pinned to the CMS schema from a base pool,
// mirroring cmd/admin's notifyPool. CMS SQL is unqualified, so search_path is
// the single source of truth for which schema the store reads. The caller owns
// (closes) the returned pool.
func cmsSchemaPool(base *pgxpool.Pool, schema string) *pgxpool.Pool {
	if base == nil {
		return nil
	}
	config := base.Config().Copy()
	config.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil
	}
	return pool
}

// newPublicCMSStore builds the CMS store for the gateway's user-facing routes.
// It returns nil unless the opt-in switch is on AND the named schema is both
// configured and migrated (to_regclass probe), so a misconfiguration never
// aborts boot and the default deployment is byte-for-byte unchanged.
//
// A non-nil store always has cms.APIIdentityResolver injected: handlers derive
// tenant/user from api.Identity installed by authenticate(), never from
// ?tenant_id= / ?user_id= or JSON body fields. Any derived pool is appended to
// closers so gateway shutdown releases it.
func newPublicCMSStore(getenv func(string) string, base *pgxpool.Pool, logger *slog.Logger, closers *[]func()) *cms.Store {
	if !cmsPublicEnabled(getenv) {
		return nil
	}
	schema := strings.TrimSpace(getenv(cmsPublicSchemaEnv))
	if schema == "" {
		warnPublicCMS(logger, "disabled: "+cmsPublicSchemaEnv+" is unset")
		return nil
	}
	if base == nil {
		warnPublicCMS(logger, "disabled: no base pool for CMS schema")
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var migrated bool
	if err := base.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, schema+".content_items").Scan(&migrated); err != nil || !migrated {
		warnPublicCMS(logger, "disabled: CMS schema is not migrated (content_items missing)")
		return nil
	}
	pool := cmsSchemaPool(base, schema)
	if pool == nil {
		warnPublicCMS(logger, "disabled: cannot derive CMS schema pool")
		return nil
	}
	if closers != nil {
		*closers = append(*closers, pool.Close)
	}
	store, err := cms.NewStore(pool, cms.Config{Schema: schema})
	if err != nil {
		warnPublicCMS(logger, "disabled: invalid CMS config: "+err.Error())
		return nil
	}
	// GET /v1/media/signed needs a signing key (503 otherwise). No file store
	// is needed: the user-facing routes read/sign only and never upload media.
	signKey := strings.TrimSpace(getenv(cmsSigningKeyEnv))
	if signKey == "" {
		signKey = "bcgame-cms-dev-signing-key-change-me"
	}
	store.WithFileStore(nil, []byte(signKey))
	store.WithPublicIdentityResolver(cms.APIIdentityResolver)
	if logger != nil {
		logger.Info("gateway: user-facing CMS routes enabled on authenticated chain", "schema", schema)
	}
	return store
}

func warnPublicCMS(logger *slog.Logger, msg string) {
	if logger != nil {
		logger.Warn("gateway: CMS public routes " + msg)
	}
}
