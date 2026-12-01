package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	diffDepositSchema  = "adm_w26_diff_deposit"
	diffLedgerSchema   = "adm_w26_diff_ledger"
	diffReportSchema   = "adm_w26_diff_report"
	diffWithdrawSchema = "adm_w26_diff_withdraw"
	diffReconSchema    = "adm_w26_diff_recon"
	diffGameSchema     = "adm_w26_diff_game"
	diffAuthSchema     = "adm_w26_diff_auth"
	diffSupportSchema  = "adm_w26_diff_support"
)

func TestAdminDiffLifecycle(t *testing.T) {
	clearAdminEnv(t)
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, defaultDatabaseURL)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("ping postgres: %v", err)
	}

	schemas := []string{
		diffDepositSchema, diffLedgerSchema, diffReportSchema, diffWithdrawSchema,
		diffReconSchema, diffGameSchema, diffAuthSchema, diffSupportSchema,
	}
	for _, schema := range schemas {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q;`, schema, schema)); err != nil {
			t.Fatalf("reset schema %s: %v", schema, err)
		}
	}
	t.Cleanup(func() {
		for _, schema := range schemas {
			if _, err := pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE;`, schema)); err != nil {
				t.Errorf("drop schema %s: %v", schema, err)
			}
		}
	})

	for _, migration := range []struct{ schema, path string }{
		{diffDepositSchema, "../../db/deposit/migrations/001_init.sql"},
		{diffDepositSchema, "../../db/deposit/migrations/002_diffs.sql"},
		{diffLedgerSchema, "../../db/ledger/migrations/001_init.sql"},
		{diffReportSchema, "../../db/report/migrations/001_admin_audit_logs.sql"},
	} {
		applyCommandMigration(t, migration.schema, migration.path)
	}

	execCommandSQL(t, diffDepositSchema, `
	INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
	VALUES ('channel-1', 't1', 'channel-1', 'bank', 'CNY', 1, 100000000);
	INSERT INTO deposit_orders
	    (id, tenant_id, user_id, channel_id, amount_minor, fee_minor, currency, status, idempotency_key, expires_at)
	VALUES ('diff-order-1', 't1', 'u1', 'channel-1', 1000, 0, 'CNY', 7, 'diff-order-1', now() + interval '1 day');
	INSERT INTO deposit_diffs
	    (id, tenant_id, order_id, user_id, type, diff_minor, currency, status)
	VALUES (1, 't1', 'diff-order-1', 'u1', 1, -1000, 'CNY', 1),
	       (2, 't2', NULL, 'u2', 2, -500, 'CNY', 1);
	SELECT setval(pg_get_serial_sequence('deposit_diffs', 'id'), 2);`)
	execCommandSQL(t, diffLedgerSchema, `
	INSERT INTO tenants (id, name, base_currency) VALUES ('t1', 'diff lifecycle', 'CNY');`)

	diffPool := commandSchemaPool(t, diffDepositSchema)
	diffReportPool := commandSchemaPool(t, diffReportSchema)
	cfg := serviceConfig{
		Version: 1, ListenAddress: "127.0.0.1:18080", AdminToken: adminToken,
		DatabaseURL: defaultDatabaseURL, PayoutChannels: "sandbox",
		Schemas: schemaConfig{
			Deposit: diffDepositSchema, Ledger: diffLedgerSchema, Report: diffReportSchema,
			Withdraw: diffWithdrawSchema, Recon: diffReconSchema, Game: diffGameSchema,
			Auth: diffAuthSchema, Risk: "adm_w26_diff_risk", Support: diffSupportSchema,
		},
	}
	maker := newDiffHandler(t, pool, cfg, "ops-maker")
	checker := newDiffHandler(t, pool, cfg, "ops-checker")
	token := "Bearer " + adminToken

	t.Run("credit approval enforces tenant actor and maker-checker", func(t *testing.T) {
		rec := serveCommandRequest(t, maker, requestCase{
			method: http.MethodPost, target: "/v1/admin/diffs/1/request-credit",
			body: `{"tenant_id":"t1","operator_id":"attacker","reason":"channel confirmed short"}`, authorization: token,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("request-credit = %d %q", rec.Code, rec.Body.String())
		}

		rec = serveCommandRequest(t, maker, requestCase{
			method: http.MethodPost, target: "/v1/admin/diffs/1/approve-credit",
			body: `{"tenant_id":"t1"}`, authorization: token,
		})
		assertAggregateErrorEnvelope(t, rec, http.StatusConflict, "DIFF_APPROVE_CREDIT_FAILED")

		rec = serveCommandRequest(t, checker, requestCase{
			method: http.MethodPost, target: "/v1/admin/diffs/1/approve-credit",
			body: `{"tenant_id":"t1","operator_id":"attacker","resolution":"peer approved credit"}`, authorization: token,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("checker approval = %d %q", rec.Code, rec.Body.String())
		}

		var diffStatus, orderStatus int16
		var submittedBy, approvedBy string
		var resolution *string
		if err := pool.QueryRow(context.Background(), fmt.Sprintf(
			`SELECT status, submitted_by, approved_by, resolution FROM %s.deposit_diffs WHERE id=1`, diffDepositSchema)).
			Scan(&diffStatus, &submittedBy, &approvedBy, &resolution); err != nil {
			t.Fatal(err)
		}
		if diffStatus != 3 || submittedBy != "ops-maker" || approvedBy != "ops-checker" {
			t.Fatalf("diff closure = status %d submitter %q approver %q", diffStatus, submittedBy, approvedBy)
		}
		if resolution == nil || *resolution != "peer approved credit" {
			t.Fatalf("credit resolution = %v, want %q", resolution, "peer approved credit")
		}
		if err := pool.QueryRow(context.Background(), fmt.Sprintf(
			`SELECT status FROM %s.deposit_orders WHERE id='diff-order-1'`, diffDepositSchema)).
			Scan(&orderStatus); err != nil {
			t.Fatal(err)
		}
		if orderStatus != 4 {
			t.Fatalf("order status = %d, want 4", orderStatus)
		}
		var walletMinor int64
		if err := pool.QueryRow(context.Background(), fmt.Sprintf(`
			SELECT b.available_minor FROM %s.ledger_accounts a
			JOIN %s.account_balances b ON b.account_id=a.id
			WHERE a.tenant_id='t1' AND a.user_id='u1'`, diffLedgerSchema, diffLedgerSchema)).Scan(&walletMinor); err != nil {
			t.Fatal(err)
		}
		if walletMinor != 1000 {
			t.Fatalf("wallet balance = %d, want 1000", walletMinor)
		}
		var journalCount int
		if err := pool.QueryRow(context.Background(), fmt.Sprintf(
			`SELECT count(*) FROM %s.ledger_journals WHERE journal_no='manual-deposit:1'`, diffLedgerSchema)).Scan(&journalCount); err != nil {
			t.Fatal(err)
		}
		if journalCount != 1 {
			t.Fatalf("manual credit journals = %d, want 1", journalCount)
		}

		rec = serveCommandRequest(t, checker, requestCase{
			method: http.MethodPost, target: "/v1/admin/diffs/1/request-credit",
			body: `{"tenant_id":"t1"}`, authorization: token,
		})
		assertAggregateErrorEnvelope(t, rec, http.StatusConflict, "DIFF_REQUEST_CREDIT_FAILED")
	})

	t.Run("reject closes diff and order with audit", func(t *testing.T) {
		id := seedCommandDiff(t, diffPool, "t1", "diff-reject-order", 7)
		rec := serveCommandRequest(t, maker, requestCase{
			method: http.MethodPost, target: fmt.Sprintf("/v1/admin/diffs/%d/reject", id),
			body:          `{"tenant_id":"t1","operator_id":"attacker","reason":"channel confirmed mismatch"}`,
			authorization: token,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("reject = %d %q", rec.Code, rec.Body.String())
		}
		assertCommandDiffClosed(t, diffPool, id, "channel confirmed mismatch", "ops-maker", 6)
		assertCommandDiffAudit(t, diffReportPool, id, "reject", "ops-maker")
	})

	t.Run("close records resolution with audit", func(t *testing.T) {
		id := seedCommandDiff(t, diffPool, "t1", "diff-close-order", 7)
		rec := serveCommandRequest(t, checker, requestCase{
			method: http.MethodPost, target: fmt.Sprintf("/v1/admin/diffs/%d/close", id),
			body:          `{"tenant_id":"t1","operator_id":"attacker","resolution":"matched manually"}`,
			authorization: token,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("close = %d %q", rec.Code, rec.Body.String())
		}
		assertCommandDiffClosed(t, diffPool, id, "matched manually", "ops-checker", 7)
		assertCommandDiffAudit(t, diffReportPool, id, "close", "ops-checker")
	})

	for _, tc := range []struct {
		name   string
		target string
	}{
		{"cross tenant credit", "/v1/admin/diffs/2/request-credit"},
		{"cross tenant approve", "/v1/admin/diffs/2/approve-credit"},
		{"cross tenant reject", "/v1/admin/diffs/2/reject"},
		{"cross tenant close", "/v1/admin/diffs/2/close"},
		{"missing credit", "/v1/admin/diffs/999/request-credit"},
		{"missing approve", "/v1/admin/diffs/999/approve-credit"},
		{"missing reject", "/v1/admin/diffs/999/reject"},
		{"missing close", "/v1/admin/diffs/999/close"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveCommandRequest(t, maker, requestCase{
				method: http.MethodPost, target: tc.target,
				body: `{"tenant_id":"t1","resolution":"missing"}`, authorization: token,
			})
			assertAggregateErrorEnvelope(t, rec, http.StatusNotFound, "DIFF_NOT_FOUND")
		})
	}

	t.Run("approval requires requested state", func(t *testing.T) {
		id := seedCommandDiff(t, diffPool, "t1", "diff-pending-approve", 1)
		rec := serveCommandRequest(t, checker, requestCase{
			method: http.MethodPost, target: fmt.Sprintf("/v1/admin/diffs/%d/approve-credit", id),
			body: `{"tenant_id":"t1"}`, authorization: token,
		})
		assertAggregateErrorEnvelope(t, rec, http.StatusConflict, "DIFF_APPROVE_CREDIT_FAILED")
	})
}

func newDiffHandler(t *testing.T, pool *pgxpool.Pool, cfg serviceConfig, actor string) http.Handler {
	t.Helper()
	cfg.AdminActor = actor
	handler, err := newHandler(cfg, pool)
	if err != nil {
		t.Fatalf("newHandler(%s): %v", actor, err)
	}
	t.Cleanup(func() {
		if closer, ok := handler.(io.Closer); ok {
			_ = closer.Close()
		}
	})
	return handler
}

func seedCommandDiff(t *testing.T, pool *pgxpool.Pool, tenantID, orderID string, orderStatus int16) int64 {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO deposit_orders
		    (id, tenant_id, user_id, channel_id, amount_minor, fee_minor, currency, status, idempotency_key, expires_at)
		VALUES ($1, $2, 'u1', 'channel-1', 1000, 0, 'CNY', $3, $1, now() + interval '1 day')`,
		orderID, tenantID, orderStatus); err != nil {
		t.Fatalf("seed order: %v", err)
	}
	var id int64
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO deposit_diffs (tenant_id, order_id, user_id, type, diff_minor, currency, status)
		VALUES ($1, $2, 'u1', 1, -1000, 'CNY', 1) RETURNING id`, tenantID, orderID).Scan(&id); err != nil {
		t.Fatalf("seed diff: %v", err)
	}
	return id
}

func assertCommandDiffClosed(t *testing.T, pool *pgxpool.Pool, id int64, resolution, actor string, orderStatus int16) {
	t.Helper()
	var status int16
	var gotResolution string
	var approvedBy string
	if err := pool.QueryRow(context.Background(), `
		SELECT status, resolution, approved_by FROM deposit_diffs WHERE id=$1`, id).
		Scan(&status, &gotResolution, &approvedBy); err != nil {
		t.Fatal(err)
	}
	if status != 3 || gotResolution != resolution || approvedBy != actor {
		t.Fatalf("closed diff = status %d resolution %q approver %q, want 3 %q %q", status, gotResolution, approvedBy, resolution, actor)
	}
	var gotOrderStatus int16
	if err := pool.QueryRow(context.Background(), `
		SELECT status FROM deposit_orders WHERE id=(SELECT order_id FROM deposit_diffs WHERE id=$1)`, id).Scan(&gotOrderStatus); err != nil {
		t.Fatal(err)
	}
	if gotOrderStatus != orderStatus {
		t.Fatalf("order status = %d, want %d", gotOrderStatus, orderStatus)
	}
}

func assertCommandDiffAudit(t *testing.T, pool *pgxpool.Pool, id int64, action, actor string) {
	t.Helper()
	var status int
	var gotActor string
	if err := pool.QueryRow(context.Background(), `
		SELECT actor, status_code FROM admin_audit_logs
		WHERE path=$1 AND status_code=200 ORDER BY id DESC LIMIT 1`,
		fmt.Sprintf("/v1/admin/diffs/%d/%s", id, action)).Scan(&gotActor, &status); err != nil {
		t.Fatal(err)
	}
	if gotActor != actor || status != http.StatusOK {
		t.Fatalf("audit = actor %q status %d, want %q 200", gotActor, status, actor)
	}
}
