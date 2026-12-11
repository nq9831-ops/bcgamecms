package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"bcgame/internal/betops"
	"bcgame/internal/ledger"
	"bcgame/internal/notify"
	"bcgame/internal/report"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"
)

// This file hosts the adapters that connect the W55-W59 BOB/CMS domains to
// existing W0 infrastructure. Keeping them in cmd/admin (the composition
// layer) avoids cross-domain imports inside internal/* packages.
//
// Money-moving adapters (ledger poster, revenue-account resolver) are
// opt-in behind OPS_MONEY_ENABLED=true. Without the flag the BOB store is
// still mounted, but supplement/cancel/recalc fail closed (ledger==nil →
// 503) so an unverified deployment can never move real funds.

const opsMoneyEnabledEnv = "OPS_MONEY_ENABLED"

func opsMoneyEnabled() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv(opsMoneyEnabledEnv)), "true")
}

// ---- ledger adapter -----------------------------------------------------

type opsLedgerAdapter struct{ store *ledger.Store }

func (a *opsLedgerAdapter) Post(ctx context.Context, tenantID, journalNo, bizType, bizRef, currency, operatorID, memo string, entries []betops.LedgerEntry) (int64, error) {
	converted := make([]ledger.Entry, 0, len(entries))
	for _, e := range entries {
		converted = append(converted, ledger.Entry{
			AccountID: e.AccountID, Bucket: e.Bucket, Direction: e.Direction, Amount: e.Amount,
		})
	}
	return a.store.Post(ctx, ledger.PostParams{
		TenantID: tenantID, JournalNo: journalNo, BizType: bizType, BizRef: bizRef,
		Currency: currency, OperatorType: 3, OperatorID: operatorID, Memo: memo, Entries: converted,
	})
}

// JournalExists lets the recovery job decide a PENDING adjustment's fate.
type opsLedgerChecker struct {
	pool   *pgxpool.Pool
	schema string
}

func (c *opsLedgerChecker) JournalExists(ctx context.Context, journalNo string) (bool, error) {
	var exists bool
	err := c.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM `+pgx.Identifier{c.schema}.Sanitize()+`.ledger_journals WHERE journal_no=$1)`, journalNo).Scan(&exists)
	return exists, err
}

// ---- revenue account resolver -------------------------------------------

// opsRevenueAccount resolves the platform revenue ledger account for a
// tenant/currency, creating it lazily (idempotent) so money paths never depend
// on a manual seed step. It lives in the ledger schema.
type opsRevenueAccount struct {
	pool   *pgxpool.Pool
	schema string
}

func (r *opsRevenueAccount) resolve(ctx context.Context, tenantID, currency string) (int64, error) {
	schema := pgx.Identifier{r.schema}.Sanitize()
	var id int64
	err := r.pool.QueryRow(ctx, `INSERT INTO `+schema+`.ledger_accounts
		(tenant_id, owner_type, user_id, currency, kind, subject, normal_side, status)
		VALUES ($1, 2, NULL, $2, 5, 'PLATFORM_REVENUE', 'C', 1)
		ON CONFLICT ON CONSTRAINT uq_account_platform DO UPDATE SET id=ledger_accounts.id
		RETURNING id`, tenantID, currency).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("admin: resolve revenue account: %w", err)
	}
	return id, nil
}

// ---- audit / alert / diff sinks -----------------------------------------

// opsAuditSink appends business audit events to report.admin_audit_logs.
// The table is an HTTP-style log; we map domain actions into its columns.
type opsAuditSink struct {
	pool   *pgxpool.Pool
	schema string
	actor  string
}

func (s *opsAuditSink) Record(ctx context.Context, tenantID, actor, action, objectType, objectID string, before, after any) error {
	if actor == "" {
		actor = s.actor
	}
	params := map[string]any{"tenant_id": tenantID, "object_type": objectType, "object_id": objectID,
		"before": before, "after": after}
	raw, _ := json.Marshal(params)
	_, err := s.pool.Exec(ctx, `INSERT INTO `+pgx.Identifier{s.schema}.Sanitize()+`.admin_audit_logs
		(actor, method, path, params_summary, status_code, ip, user_agent, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		actor, "OPS", action, string(raw), 200, "", "betops", time.Now().UTC())
	return err
}

// opsAlertSink is a fail-soft operational alert writer: it appends to the
// admin audit log with an ALERT marker. No external pager is contacted.
type opsAlertSink struct{ audit *opsAuditSink }

func (s *opsAlertSink) Alert(ctx context.Context, tenantID, kind, subject, detail string) error {
	if s == nil || s.audit == nil {
		return nil
	}
	return s.audit.Record(ctx, tenantID, "system", "ops.alert:"+kind, "alert", subject,
		nil, map[string]string{"subject": subject, "detail": detail})
}

// opsDiffSink opens a reconciliation finding in the recon schema for a money
// shortfall that BOB could not post atomically.
type opsDiffSink struct {
	pool   *pgxpool.Pool
	schema string
}

func (s *opsDiffSink) OpenDiff(ctx context.Context, tenantID, bizType, bizRef, currency string, amountMinor int64, reason string) error {
	if s == nil || s.pool == nil {
		return nil
	}
	details, _ := json.Marshal(map[string]any{
		"biz_type": bizType, "currency": currency, "amount_minor": amountMinor, "reason": reason,
	})
	_, err := s.pool.Exec(ctx, `INSERT INTO `+pgx.Identifier{s.schema}.Sanitize()+`.recon_integrity_findings
		(tenant_id, kind, ref, currency, details)
		VALUES ($1,$2,$3,$4,$5::jsonb)`,
		tenantID, "bob_shortfall", bizRef, currency, string(details))
	return err
}

// ---- notifier adapter ---------------------------------------------------

type opsNotifier struct{ sender *notify.InAppSender }

func (n *opsNotifier) Notify(ctx context.Context, tenantID, userID, topic, subject, body string) error {
	if n == nil || n.sender == nil {
		return nil
	}
	return n.sender.Send(ctx, notify.Message{
		TenantID: tenantID, UserID: userID,
		EventID: "ops-" + ulid.Make().String(), EventKey: topic,
		Topic: topic, TemplateCode: topic, Subject: subject, Body: body, Locale: "zh-CN",
	})
}

// ---- CMS review checker -------------------------------------------------

// opsReviewChecker treats a content item as approved when an approval record
// for object_type='cms.content' reached StatusApproved (2). Fail closed: any
// missing approval or query error denies publish.
type opsReviewChecker struct {
	pool   *pgxpool.Pool
	schema string
}

func (c *opsReviewChecker) Approved(ctx context.Context, tenantID, objectType, objectID string) (bool, error) {
	if c == nil || c.pool == nil {
		return false, nil
	}
	var status int16
	err := c.pool.QueryRow(ctx, `SELECT status FROM `+pgx.Identifier{c.schema}.Sanitize()+`.approvals
		WHERE tenant_id=$1 AND object_type=$2 AND object_id=$3 AND status=2
		ORDER BY created_at DESC LIMIT 1`, tenantID, objectType, objectID).Scan(&status)
	if err == pgx.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return status == 2, nil
}

// ---- CMS ODS sink -------------------------------------------------------

type opsODSSink struct {
	pool   *pgxpool.Pool
	schema string
}

func (s *opsODSSink) Emit(ctx context.Context, tenantID, eventName, userID, deviceID, page, module string, attrs map[string]any) error {
	if s == nil || s.pool == nil {
		return nil
	}
	raw, _ := json.Marshal(attrs)
	_, err := s.pool.Exec(ctx, `INSERT INTO `+pgx.Identifier{s.schema}.Sanitize()+`.report_ods_events
		(event_id, tenant_id, event_name, user_id, device_id, session_id, ts_client, ts_server,
		 page, module, platform, app_version, locale, currency, attributes)
		VALUES ($1,$2,$3,$4,$5,$6,now(),now(),$7,$8,$9,$10,$11,$12,$13::jsonb)
		ON CONFLICT DO NOTHING`,
		ulid.Make().String(), tenantID, eventName, nullableText(userID), deviceID, "ops",
		page, module, "admin", "ops", "zh-CN", "CNY", string(raw))
	return err
}

func nullableText(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// cmsTelemetrySink adapts the W65 shared TelemetryStore to the W0 cms.ODSSink
// surface. Unlike opsODSSink, it validates events/attributes against the
// frozen schema and stamps source=cms so CMS and H5 telemetry share one ODS
// table with provenance. The signature of EmitCMS matches ODSSink.Emit exactly.
type cmsTelemetrySink struct {
	store *report.TelemetryStore
}

func (s *cmsTelemetrySink) Emit(ctx context.Context, tenantID, eventName, userID, deviceID, page, module string, attrs map[string]any) error {
	if s == nil || s.store == nil {
		return nil
	}
	return s.store.EmitCMS(ctx, tenantID, eventName, userID, deviceID, page, module, attrs)
}

// ---- corrected payout resolver ------------------------------------------

// BOB batch recalc needs an authoritative corrected payout per bet. There is
// no rules engine in this build, so the resolver is deliberately absent:
// RunBatchChunk skips bets it cannot resolve rather than guessing a number.
// A future window can inject one via WithCorrectedPayoutResolver.
