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
	"bcgame/internal/report"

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
		// W65 EmitCMS owns the shared ODS table and stamps source=cms. It needs
		// the 006 migration (source column + telemetry_schemas registry); on
		// stage-2-only deployments fall back to the legacy writer so published
		// content never loses its best-effort impression telemetry.
		if sink := cmsSinkFor(ctx, pool, cfg.Report, logger); sink != nil {
			store.WithODSSink(sink)
		}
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

// columnExists probes information_schema for a schema-qualified column. Used
// to detect the 006 telemetry migration (report_ods_events.source) without
// assuming it ran on every deployment.
func columnExists(ctx context.Context, pool *pgxpool.Pool, schema, table, column string) bool {
	if pool == nil || schema == "" {
		return false
	}
	var exists bool
	err := pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM information_schema.columns
		WHERE table_schema=$1 AND table_name=$2 AND column_name=$3)`, schema, table, column).Scan(&exists)
	return err == nil && exists
}

// cmsSinkFor selects the W65 shared telemetry sink when the report schema has
// the 006 migration (source column + telemetry_schemas registry). Otherwise it
// falls back to the legacy W0 ODS writer, keeping stage-2 deployments intact.
// Both paths are best-effort; a nil sink disables telemetry without failing CMS.
func cmsSinkFor(ctx context.Context, pool *pgxpool.Pool, schema string, logger *slog.Logger) cms.ODSSink {
	if pool == nil || schema == "" {
		return &opsODSSink{pool: pool, schema: schema}
	}
	if columnExists(ctx, pool, schema, "report_ods_events", "source") &&
		tableExists(ctx, pool, schema, "telemetry_schemas") {
		store, err := report.NewTelemetryStore(pool, report.TelemetryConfig{ReportSchema: schema})
		if err == nil {
			if logger != nil {
				logger.Info("ops: CMS telemetry via W65 EmitCMS (source=cms)", "schema", schema)
			}
			return &cmsTelemetrySink{store: store}
		}
		if logger != nil {
			logger.Warn("ops: W65 telemetry store unavailable, falling back to legacy ODS sink", "err", err)
		}
	}
	return &opsODSSink{pool: pool, schema: schema}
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
