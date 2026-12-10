package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"bcgame/internal/betops"
	"bcgame/internal/cms"
	"bcgame/internal/filestore"
	"bcgame/internal/ledger"
	"bcgame/internal/notify"

	"github.com/jackc/pgx/v5/pgxpool"
)

// cmsFileStore returns the W0 filestore used for CMS media uploads. Local is
// the default; a remote HTTP filestore can be selected via CMS_FILESTORE_URL.
func cmsFileStore() (filestore.Store, error) {
	if url := strings.TrimSpace(os.Getenv("CMS_FILESTORE_URL")); url != "" {
		return filestore.NewHTTP(url, os.Getenv("CMS_FILESTORE_TOKEN"), 10*time.Second, 10<<20)
	}
	root := strings.TrimSpace(os.Getenv("CMS_FILES_DIR"))
	if root == "" {
		root = "./cms-media"
	}
	return filestore.NewLocal(root, 10<<20)
}

func cmsSigningKey() string {
	if key := strings.TrimSpace(os.Getenv("CMS_SIGNING_KEY")); key != "" {
		return key
	}
	// Dev-only fallback; production must set CMS_SIGNING_KEY.
	return "bcgame-cms-dev-signing-key-change-me"
}

// wireOpsDomains constructs the W55-W59 BOB/CMS stores and returns their
// route registrations for the admin handler. It is fail-soft: an unconfigured
// or unmigrated schema disables the affected domain without aborting boot.
//
// Money paths (supplement/cancel/recalc) are additionally gated behind
// OPS_MONEY_ENABLED=true; without it the ledger adapter is not injected and
// those endpoints fail closed with 503.
func wireOpsDomains(pool *pgxpool.Pool, cfg schemaConfig, actor string, logger *slog.Logger, aggregatePool *pgxpool.Pool) ([]func(*http.ServeMux), error) {
	ctx := context.Background()
	var registrations []func(*http.ServeMux)

	// ---- BOB (betops): tables live in the game schema --------------------
	if tableExists(ctx, pool, cfg.Game, "bets") && tableExists(ctx, pool, cfg.Game, "bet_exceptions") {
		store, err := betops.NewStore(pool, betops.Config{
			Schema: cfg.Game, LedgerSchema: cfg.Ledger,
		})
		if err != nil {
			return nil, fmt.Errorf("admin: betops: %w", err)
		}
		audit := &opsAuditSink{pool: pool, schema: cfg.Report, actor: actor}
		store.WithAuditSink(audit)
		store.WithAlerts(&opsAlertSink{audit: audit})
		// Notifications use a notify-schema pool when configured; fail-soft
		// otherwise (nil notifier is a no-op).
		if cfg.Notify != "" {
			store.WithNotifier(&opsNotifier{sender: notify.NewInAppSender(notifyPool(pool, cfg.Notify))})
		}
		store.WithDiffSink(&opsDiffSink{pool: pool, schema: cfg.Recon})

		if opsMoneyEnabled() && aggregatePool != nil {
			lg := ledger.NewStore(aggregatePool)
			store.WithLedger(&opsLedgerAdapter{store: lg})
			store.WithLedgerChecker(&opsLedgerChecker{pool: pool, schema: cfg.Ledger})
			rev := &opsRevenueAccount{pool: pool, schema: cfg.Ledger}
			store.WithRevenueAccount(rev.resolve)
		}
		registrations = append(registrations, store.RegisterRoutes)
		if logger != nil {
			logger.Info("ops: BOB routes enabled", "schema", cfg.Game, "money", opsMoneyEnabled())
		}
	} else if logger != nil {
		logger.Warn("ops: BOB routes disabled (game schema not migrated)")
	}

	// ---- CMS: tables live in an opt-in schema ----------------------------
	if cfg.CMS != "" && tableExists(ctx, pool, cfg.CMS, "content_items") {
		store, err := cms.NewStore(pool, cms.Config{Schema: cfg.CMS})
		if err != nil {
			return nil, fmt.Errorf("admin: cms: %w", err)
		}
		store.WithReviewChecker(&opsReviewChecker{pool: pool, schema: cfg.Admin})
		store.WithODSSink(&opsODSSink{pool: pool, schema: cfg.Report})
		if files, err := cmsFileStore(); err == nil {
			store.WithFileStore(files, []byte(cmsSigningKey()))
		}
		registrations = append(registrations, store.RegisterRoutes)
		if logger != nil {
			logger.Info("ops: CMS routes enabled", "schema", cfg.CMS)
		}
	} else if logger != nil {
		logger.Warn("ops: CMS routes disabled (ADMIN_CMS_SCHEMA unset or unmigrated)")
	}

	return registrations, nil
}

// tableExists probes to_regclass for a schema-qualified table without
// requiring the table to be present. Used for fail-soft feature gating.
func tableExists(ctx context.Context, pool *pgxpool.Pool, schema, table string) bool {
	if pool == nil || schema == "" {
		return false
	}
	var exists bool
	err := pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, schema+"."+table).Scan(&exists)
	return err == nil && exists
}

// notifyPool derives a pool pinned to the notify schema from the base pool,
// matching how cmd/gateway wires its notify DSN.
func notifyPool(base *pgxpool.Pool, schema string) *pgxpool.Pool {
	config := base.Config().Copy()
	config.ConnConfig.RuntimeParams["search_path"] = schema
	p, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil
	}
	return p
}
