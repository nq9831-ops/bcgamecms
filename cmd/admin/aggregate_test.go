package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"bcgame/internal/api"
	"bcgame/internal/ledger"
	"bcgame/internal/withdraw"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	aggregateDepositSchema  = "adm_all_deposit"
	aggregateWithdrawSchema = "adm_all_withdraw"
	aggregateReconSchema    = "adm_all_recon"
	aggregateLedgerSchema   = "adm_all_ledger"
	aggregateReportSchema   = "adm_all_report"
	aggregateGameSchema     = "adm_all_game"
	aggregateAuthSchema     = "adm_all_auth"
	aggregateSupportSchema  = "adm_all_support"
	aggregateActor          = "ops-aggregate"
)

func TestPayoutAdaptersRejectSandboxInProduction(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("ALLOW_SANDBOX_PAYOUT", "")
	for _, raw := range []string{"", "sandbox", "sandbox,sandbox"} {
		if _, err := payoutAdapters(raw); err == nil {
			t.Fatalf("production sandbox channels %q must fail", raw)
		}
	}
	t.Setenv("ALLOW_SANDBOX_PAYOUT", "true")
	adapters, err := payoutAdapters("")
	if err != nil || adapters["sandbox"] == nil {
		t.Fatalf("explicit production sandbox override = %v, err=%v", adapters, err)
	}
}

func TestAdminAggregateRoutes(t *testing.T) {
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
		aggregateDepositSchema, aggregateWithdrawSchema, aggregateReconSchema,
		aggregateLedgerSchema, aggregateReportSchema, aggregateGameSchema,
		aggregateAuthSchema, aggregateSupportSchema,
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
		{aggregateDepositSchema, "../../db/deposit/migrations/001_init.sql"},
		{aggregateDepositSchema, "../../db/deposit/migrations/002_diffs.sql"},
		{aggregateWithdrawSchema, "../../db/withdraw/migrations/001_init.sql"},
		{aggregateWithdrawSchema, "../../db/withdraw/migrations/002_payout.sql"},
		{aggregateWithdrawSchema, "../../db/withdraw/migrations/003_payee_display.sql"},
		{aggregateWithdrawSchema, "../../db/withdraw/migrations/006_withdrawal_method_id.sql"},
		{aggregateReconSchema, "../../db/recon/migrations/001_init.sql"},
		{aggregateReconSchema, "../../db/recon/migrations/002_integrity.sql"},
		{aggregateLedgerSchema, "../../db/ledger/migrations/001_init.sql"},
		{aggregateLedgerSchema, "../../db/ledger/migrations/002_platform_subjects.sql"},
		{aggregateReportSchema, "../../db/report/migrations/001_admin_audit_logs.sql"},
	} {
		applyCommandMigration(t, migration.schema, migration.path)
	}

	execCommandSQL(t, aggregateWithdrawSchema, `
		INSERT INTO payee_accounts (id, tenant_id, user_id, name_hash, account_no_hash, verified)
		VALUES ('agg-payee', 't1', 'u1', '\x00', '\x01', true);`)
	execCommandSQL(t, aggregateLedgerSchema, `
		INSERT INTO tenants (id, name, base_currency) VALUES ('t1', 'aggregate', 'CNY');`)

	ledgerPool := commandSchemaPool(t, aggregateLedgerSchema)
	withdrawPool := commandSchemaPool(t, aggregateWithdrawSchema)
	reconPool := commandSchemaPool(t, aggregateReconSchema)
	ledgerStore := ledger.NewStore(ledgerPool)
	walletID, err := ledgerStore.CreateAccount(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatalf("create wallet: %v", err)
	}
	transitID, err := ledgerStore.EnsurePlatformAccount(ctx, "t1", "CHANNEL_IN_TRANSIT", "CNY")
	if err != nil {
		t.Fatalf("create transit: %v", err)
	}
	if _, err := ledgerStore.Post(ctx, ledger.PostParams{
		TenantID: "t1", JournalNo: "aggregate:seed", BizType: "adjust", BizRef: "u1", Currency: "CNY",
		OperatorType: 1, OperatorID: "test",
		Entries: []ledger.Entry{
			{AccountID: transitID, Bucket: 1, Direction: "D", Amount: 100000},
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: 100000},
		},
	}); err != nil {
		t.Fatalf("fund wallet: %v", err)
	}
	withdrawStore := withdraw.NewStore(withdrawPool)
	orderID := func(key string) string {
		t.Helper()
		id, err := withdrawStore.CreateWithdrawalOrder(ctx, ledgerStore, "t1", "u1", "agg-payee", "CNY", 1000, 0, key)
		if err != nil {
			t.Fatalf("create withdrawal %s: %v", key, err)
		}
		return id
	}
	approveID := orderID("aggregate-approve")
	rejectID := orderID("aggregate-reject")
	payoutID := orderID("aggregate-payout")

	cfg := serviceConfig{
		Version: 1, ListenAddress: "127.0.0.1:18080", AdminToken: adminToken,
		AdminActor: aggregateActor, DatabaseURL: defaultDatabaseURL, PayoutChannels: "sandbox",
		Schemas: schemaConfig{
			Deposit: aggregateDepositSchema, Withdraw: aggregateWithdrawSchema,
			Recon: aggregateReconSchema, Ledger: aggregateLedgerSchema, Game: aggregateGameSchema,
			Auth: aggregateAuthSchema, Report: aggregateReportSchema, Risk: "adm_aggregate_risk", Support: aggregateSupportSchema,
		},
	}
	handler, err := newHandler(cfg, pool)
	if err != nil {
		t.Fatalf("newHandler: %v", err)
	}
	t.Cleanup(func() {
		if closer, ok := handler.(io.Closer); ok {
			_ = closer.Close()
		}
	})
	token := "Bearer " + adminToken

	for _, tc := range []struct{ method, target string }{
		{http.MethodPost, "/v1/admin/withdrawals/any/approve"},
		{http.MethodPost, "/v1/admin/withdrawals/any/reject"},
		{http.MethodPost, "/v1/admin/withdrawals/any/payout"},
		{http.MethodGet, "/v1/admin/withdrawals/any/payout"},
		{http.MethodPost, "/v1/admin/recon/batches/import"},
		{http.MethodGet, "/v1/admin/recon/entries"},
		{http.MethodPost, "/v1/admin/recon/entries/1/close"},
		{http.MethodGet, "/v1/admin/recon/integrity"},
		{http.MethodPost, "/v1/admin/recon/integrity/1/close"},
	} {
		rec := serveCommandRequest(t, handler, requestCase{method: tc.method, target: tc.target})
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthorized %s %s = %d, want 401; body=%s", tc.method, tc.target, rec.Code, rec.Body.String())
		}
		assertAggregateErrorEnvelope(t, rec, http.StatusUnauthorized, "UNAUTHORIZED")
	}

	for _, tc := range []struct{ method, target, body string }{
		{http.MethodPost, "/v1/admin/withdrawals/any/payout", `{"tenant_id":"t1","channel":"unknown","operator_id":"attacker"}`},
		{http.MethodGet, "/v1/admin/withdrawals/any/payout?tenant_id=t1&channel=unknown&operator_id=attacker", ""},
	} {
		rec := serveCommandRequest(t, handler, requestCase{method: tc.method, target: tc.target, body: tc.body, authorization: token})
		assertAggregateErrorEnvelope(t, rec, http.StatusBadRequest, "PAYOUT_CHANNEL_UNKNOWN")
	}

	rec := serveCommandRequest(t, handler, requestCase{
		method: http.MethodPost, target: "/v1/admin/withdrawals/" + approveID + "/approve",
		body: `{"tenant_id":"t1","operator_id":"attacker"}`, authorization: token,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("approve = %d %s", rec.Code, rec.Body.String())
	}
	var approvalActor string
	if err := withdrawPool.QueryRow(ctx, `SELECT operator_id FROM withdrawal_approvals WHERE withdrawal_id=$1`, approveID).Scan(&approvalActor); err != nil {
		t.Fatalf("read approval actor: %v", err)
	}
	if approvalActor != aggregateActor {
		t.Fatalf("approval actor = %q, want server actor %q", approvalActor, aggregateActor)
	}

	rec = serveCommandRequest(t, handler, requestCase{
		method: http.MethodPost, target: "/v1/admin/withdrawals/" + rejectID + "/reject",
		body: `{"tenant_id":"t1","reject_code":"MANUAL_REVIEW","reject_note":"rejected","operator_id":"attacker"}`, authorization: token,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("reject = %d %s", rec.Code, rec.Body.String())
	}

	rec = serveCommandRequest(t, handler, requestCase{
		method: http.MethodPost, target: "/v1/admin/withdrawals/" + payoutID + "/approve",
		body: `{"tenant_id":"t1","operator_id":"attacker"}`, authorization: token,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("approve payout order = %d %s", rec.Code, rec.Body.String())
	}
	rec = serveCommandRequest(t, handler, requestCase{
		method: http.MethodPost, target: "/v1/admin/withdrawals/" + payoutID + "/payout",
		body: `{"tenant_id":"t1","operator_id":"attacker"}`, authorization: token,
	})
	var started withdraw.PayoutAttempt
	decodeCommandJSON(t, rec, &started)
	if rec.Code != http.StatusOK || started.Status != withdraw.PayoutSucceeded || started.Channel != "sandbox" {
		t.Fatalf("default sandbox payout = %d %+v body=%s", rec.Code, started, rec.Body.String())
	}
	rec = serveCommandRequest(t, handler, requestCase{
		method: http.MethodGet, target: "/v1/admin/withdrawals/" + payoutID + "/payout?tenant_id=t1&operator_id=attacker", authorization: token,
	})
	var confirmed withdraw.PayoutAttempt
	decodeCommandJSON(t, rec, &confirmed)
	if rec.Code != http.StatusOK || confirmed.Status != withdraw.PayoutSucceeded {
		t.Fatalf("default sandbox query = %d %+v body=%s", rec.Code, confirmed, rec.Body.String())
	}
	var payoutStatus int16
	if err := withdrawPool.QueryRow(ctx, `SELECT status FROM withdrawal_orders WHERE id=$1`, payoutID).Scan(&payoutStatus); err != nil || payoutStatus != 5 {
		t.Fatalf("payout order status = %d, err=%v", payoutStatus, err)
	}

	csvBody := "channel_order_id,merchant_order_id,amount_minor,currency,status,occurred_at,direction\n" +
		"agg-channel-1,,500,CNY,SUCCESS,2026-01-02T00:00:00Z,in\n"
	rec = serveAggregateMultipart(t, handler, "/v1/admin/recon/batches/import", token, map[string]string{
		"tenant_id": "t1", "channel_id": "bank_cn_01", "biz_date": "2026-01-02",
	}, "statement.csv", []byte(csvBody))
	if rec.Code != http.StatusCreated {
		t.Fatalf("import recon = %d %s", rec.Code, rec.Body.String())
	}
	var imported struct {
		BatchID string `json:"batch_id"`
	}
	decodeCommandJSON(t, rec, &imported)
	if imported.BatchID == "" {
		t.Fatal("import response has no batch_id")
	}
	rec = serveCommandRequest(t, handler, requestCase{
		method: http.MethodGet, target: "/v1/admin/recon/entries?tenant_id=t1&batch_id=" + imported.BatchID, authorization: token,
	})
	var entries []struct {
		ID int64 `json:"id"`
	}
	decodeCommandJSON(t, rec, &entries)
	if rec.Code != http.StatusOK || len(entries) != 1 {
		t.Fatalf("list recon entries = %d %+v body=%s", rec.Code, entries, rec.Body.String())
	}
	rec = serveCommandRequest(t, handler, requestCase{
		method: http.MethodPost, target: fmt.Sprintf("/v1/admin/recon/entries/%d/close", entries[0].ID),
		body: `{"tenant_id":"t1","operator_id":"attacker","resolution":"channel confirmed"}`, authorization: token,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("close recon entry = %d %s", rec.Code, rec.Body.String())
	}
	var closedBy string
	if err := reconPool.QueryRow(ctx, `SELECT closed_by FROM recon_entries WHERE id=$1`, entries[0].ID).Scan(&closedBy); err != nil {
		t.Fatalf("read recon closure: %v", err)
	}
	if closedBy != aggregateActor {
		t.Fatalf("recon closed_by = %q, want %q", closedBy, aggregateActor)
	}

	var findingID int64
	if err := reconPool.QueryRow(ctx, `
		INSERT INTO recon_integrity_findings (tenant_id, kind, ref, details)
		VALUES ('t1', 'balance_mismatch', 'agg-finding', '{}'::jsonb) RETURNING id`).Scan(&findingID); err != nil {
		t.Fatalf("seed integrity finding: %v", err)
	}
	rec = serveCommandRequest(t, handler, requestCase{
		method: http.MethodGet, target: "/v1/admin/recon/integrity?tenant_id=t1&limit=10", authorization: token,
	})
	var findings []struct {
		ID int64 `json:"id"`
	}
	decodeCommandJSON(t, rec, &findings)
	if rec.Code != http.StatusOK || len(findings) != 1 || findings[0].ID != findingID {
		t.Fatalf("list integrity = %d %+v body=%s", rec.Code, findings, rec.Body.String())
	}
	rec = serveCommandRequest(t, handler, requestCase{
		method: http.MethodPost, target: fmt.Sprintf("/v1/admin/recon/integrity/%d/close", findingID),
		body: `{"tenant_id":"t1","operator_id":"attacker","resolution":"ledger repaired"}`, authorization: token,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("close integrity = %d %s", rec.Code, rec.Body.String())
	}
	var integrityActor string
	if err := reconPool.QueryRow(ctx, `SELECT operator_id FROM recon_integrity_findings WHERE id=$1`, findingID).Scan(&integrityActor); err != nil {
		t.Fatalf("read integrity closure: %v", err)
	}
	if integrityActor != aggregateActor {
		t.Fatalf("integrity operator = %q, want %q", integrityActor, aggregateActor)
	}

	var untrustedActors int
	if err := pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT count(*) FROM %q.admin_audit_logs WHERE actor NOT IN ('anonymous', $1)`, aggregateReportSchema), aggregateActor).Scan(&untrustedActors); err != nil {
		t.Fatalf("audit actor query: %v", err)
	}
	if untrustedActors != 0 {
		t.Fatalf("audit contains %d untrusted actors", untrustedActors)
	}
}

func commandSchemaPool(t *testing.T, schema string) *pgxpool.Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig(defaultDatabaseURL)
	if err != nil {
		t.Fatalf("parse postgres config: %v", err)
	}
	config.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("connect schema %s: %v", schema, err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(context.Background()); err != nil {
		t.Fatalf("ping schema %s: %v", schema, err)
	}
	return pool
}

func serveAggregateMultipart(t *testing.T, handler http.Handler, target, token string, fields map[string]string, filename string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for key, value := range fields {
		if err := writer.WriteField(key, value); err != nil {
			t.Fatalf("write multipart field: %v", err)
		}
	}
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("create multipart file: %v", err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatalf("write multipart file: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, target, &body)
	req.Header.Set("Authorization", token)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func assertAggregateErrorEnvelope(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, status, rec.Body.String())
	}
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		RequestID string `json:"request_id"`
	}
	decodeCommandJSON(t, rec, &envelope)
	if envelope.Error.Code != code || strings.TrimSpace(envelope.Error.Message) == "" {
		t.Fatalf("error envelope = %+v, want code %q and message; body=%s", envelope, code, rec.Body.String())
	}
	if envelope.RequestID == "" {
		t.Fatalf("aggregate error missing request_id: %s", rec.Body.String())
	}
	if got := rec.Header().Get(api.RequestIDHeader); got != envelope.RequestID {
		t.Fatalf("aggregate error request header = %q, body request_id = %q", got, envelope.RequestID)
	}
}
