package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"bcgame/internal/admin"
	"bcgame/internal/approval"
	"bcgame/internal/betops"
	"bcgame/internal/export"
	"bcgame/internal/notify"
	"bcgame/internal/report"
	"bcgame/internal/support"

	"github.com/jackc/pgx/v5/pgxpool"
)

// wirePhase3Domains constructs the W60-W65 CS/report stores and returns their
// route registrations for the admin handler. It follows the W55-W59 wiring
// contract: every domain is opt-in on an explicit schema and fail-soft when its
// tables are absent, so deployments that predate a migration boot unchanged.
//
// Security boundary: only admin-domain routes are mounted here. User-facing
// routes (chat sessions, user tickets, telemetry ingest) stay off the public
// gateway because their identity model is still under review (roadmap §22).
// W64 scope is derived from the admin-authenticated request — tenant from the
// authorization middleware, actor from service config — never from a query
// parameter. The admin authorizeRoutes chain has already applied routePermission
// (reports.view / reports.export / export.view) before these handlers run.
func wirePhase3Domains(pool *pgxpool.Pool, cfg schemaConfig, actor string, logger *slog.Logger) ([]func(*http.ServeMux), error) {
	ctx := context.Background()
	var registrations []func(*http.ServeMux)

	// Evidence adapter reads bet snapshots from the game schema when migrated.
	// A nil evidence source is safe: W62 marks every field as missing.
	var evidence support.EvidenceSource
	if cfg.Game != "" && tableExists(ctx, pool, cfg.Game, "bets") {
		betStore, err := betops.NewStore(pool, betops.Config{Schema: cfg.Game, LedgerSchema: cfg.Ledger})
		if err != nil {
			return nil, err
		}
		evidence = &phase3EvidenceSource{betStore: betStore}
	}

	// Shared approval centre (admin schema) gates W62 refunds and W64 exports.
	var approvalStore *approval.Store
	if cfg.Admin != "" && tableExists(ctx, pool, cfg.Admin, "approvals") {
		var err error
		approvalStore, err = approval.NewStore(pool, approval.Config{Schema: cfg.Admin})
		if err != nil {
			return nil, err
		}
	}

	// Notification sender (notify schema) is optional; nil is a no-op.
	var notifier notify.Sender
	if cfg.Notify != "" {
		notifier = notify.NewInAppSender(notifyPool(pool, cfg.Notify))
	}

	// ---- W62 dispute (support schema, approval + evidence deps) ----------
	if cfg.Support != "" && tableExists(ctx, pool, cfg.Support, "cs_disputes") {
		deps := support.DisputeDeps{
			WindowDays: 30,
			Evidence:   evidence,
			Notifier:   notifier,
			InApp:      notifier,
		}
		if approvalStore != nil {
			deps.Approvals = &phase3ApprovalRequester{store: approvalStore}
		}
		disputeStore, err := support.NewDisputeStore(pool, cfg.Support, deps)
		if err != nil {
			return nil, err
		}
		registrations = append(registrations, disputeStore.RegisterDisputeRoutes)
		if logger != nil {
			logger.Info("phase3: W62 dispute routes enabled", "schema", cfg.Support, "approvals", deps.Approvals != nil)
		}
	}

	// ---- W64 reports (report schema, W0 export contract) -----------------
	// W64 needs the admin schema for export_jobs; without it the store cannot
	// be constructed, so stay fail-soft and leave the routes unmounted.
	if cfg.Report != "" && cfg.Admin != "" && tableExists(ctx, pool, cfg.Report, "report_definitions") {
		store, err := report.NewW64Store(pool, report.W64Config{
			ReportSchema: cfg.Report, AdminSchema: cfg.Admin,
			PIISchema: cfg.Auth, DepositSchema: cfg.Deposit, WithdrawSchema: cfg.Withdraw,
			GameSchema: cfg.Game,
		})
		if err != nil {
			return nil, err
		}
		if approvalStore != nil {
			signingKey := strings.TrimSpace(os.Getenv("EXPORT_SIGNING_KEY"))
			if len(signingKey) < 32 {
				signingKey = "admin-w64-export-signing-key-fallback-32"
			}
			exportStore, err := export.NewStore(pool, export.Config{
				Schema: cfg.Admin, ApprovalSchema: cfg.Admin, SigningKey: []byte(signingKey),
			}, approvalStore)
			if err == nil {
				store.SetExporter(&phase3Exporter{store: exportStore})
			} else if logger != nil {
				logger.Warn("phase3: export centre disabled", "reason", err)
			}
		}
		reportActor := actor
		if reportActor == "" {
			reportActor = "admin"
		}
		// Register through the callback form so each handler is wrapped with a
		// server-derived W64Scope before it runs.
		registrations = append(registrations, func(mux *http.ServeMux) {
			store.RegisterReportRoutesWith(func(method, pattern string, handler http.HandlerFunc) {
				mux.HandleFunc(method+" "+pattern, func(w http.ResponseWriter, r *http.Request) {
					scope := phase3W64Scope(admin.EffectiveTenantID(r), reportActor)
					handler(w, r.WithContext(report.WithW64Scope(r.Context(), scope)))
				})
			})
		})
		if logger != nil {
			logger.Info("phase3: W64 report routes enabled", "schema", cfg.Report)
		}
	}

	return registrations, nil
}

// phase3W64Scope builds the server-trusted reporting scope. tenantID comes from
// admin.EffectiveTenantID (set only after authorizeRoutes validated the request);
// actor comes from service config. Permissions mirror the codes admin already
// checked at the route gate — W64 re-checks them from this trusted scope.
func phase3W64Scope(tenantID, actor string) report.W64Scope {
	return report.W64Scope{
		TenantID: tenantID, UserID: actor,
		Permissions: []string{"reports.view", "reports.export", "export.view"},
	}
}
