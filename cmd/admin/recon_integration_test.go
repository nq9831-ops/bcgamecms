package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	w28ReconSchema  = "adm_w28_recon"
	w28AdminSchema  = "adm_w28_admin"
	w28ReportSchema = "adm_w28_report"
	w28Actor        = "recon-operator"
)

func TestAdminReconDepthRoutesUseRBAC(t *testing.T) {
	clearAdminEnv(t)
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, defaultDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	schemas := []string{
		"adm_w28_deposit", "adm_w28_withdraw", w28ReconSchema, "adm_w28_ledger",
		w28ReportSchema, "adm_w28_game", "adm_w28_auth", "adm_w28_support",
		w28AdminSchema, "adm_w28_risk",
	}
	for _, schema := range schemas {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q;`, schema, schema)); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, schema := range schemas {
			if _, err := pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE;`, schema)); err != nil {
				t.Errorf("drop %s: %v", schema, err)
			}
		}
	})
	for _, migration := range []struct{ schema, path string }{
		{"adm_w28_deposit", "../../db/deposit/migrations/001_init.sql"},
		{"adm_w28_deposit", "../../db/deposit/migrations/002_diffs.sql"},
		{"adm_w28_withdraw", "../../db/withdraw/migrations/001_init.sql"},
		{w28ReconSchema, "../../db/recon/migrations/001_init.sql"},
		{w28ReconSchema, "../../db/recon/migrations/002_integrity.sql"},
		{w28ReconSchema, "../../db/recon/migrations/003_aging_index.sql"},
		{w28AdminSchema, "../../db/admin/migrations/001_rbac.sql"},
		{w28AdminSchema, "../../db/recon/migrations/004_recon_permissions.sql"},
		{w28ReportSchema, "../../db/report/migrations/001_admin_audit_logs.sql"},
	} {
		applyCommandMigration(t, migration.schema, migration.path)
	}
	var reconPermissions int
	if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %q.permissions WHERE code IN ('recon.import', 'recon.view', 'recon.run')`, w28AdminSchema)).Scan(&reconPermissions); err != nil || reconPermissions != 3 {
		t.Fatalf("recon permissions = %d, %v", reconPermissions, err)
	}
	execCommandSQL(t, w28AdminSchema, `
		INSERT INTO admin_users (id, username, status) OVERRIDING SYSTEM VALUE VALUES (1, 'recon-operator', 1);
		INSERT INTO roles (id, tenant_id, code, name) OVERRIDING SYSTEM VALUE VALUES
			(1, 't1', 'recon', 'Recon'), (2, 't2', 'recon', 'Recon');
		INSERT INTO admin_user_roles (tenant_id, admin_user_id, role_id) VALUES ('t1', 1, 1);`)
	execCommandSQL(t, "adm_w28_withdraw", `
		INSERT INTO payee_accounts (id, tenant_id, user_id, name_hash, account_no_hash, verified)
		VALUES ('w28-payee', 't1', 'u1', '\x00', '\x01', true);
		INSERT INTO withdrawal_orders
			(id, tenant_id, user_id, payee_id, amount_minor, currency, status, idempotency_key, payout_channel, payout_ref, paid_at)
		VALUES ('w28-withdrawal', 't1', 'u1', 'w28-payee', 100, 'CNY', 4, 'w28-key', 'bank_cn_01', 'w28-channel', '2026-01-10T01:00:00Z');`)
	cfg := serviceConfig{
		Version: 1, ListenAddress: "127.0.0.1:18080", AdminToken: adminToken, AdminActor: w28Actor,
		DatabaseURL: defaultDatabaseURL, PayoutChannels: "sandbox",
		Schemas: schemaConfig{
			Deposit: "adm_w28_deposit", Withdraw: "adm_w28_withdraw", Recon: w28ReconSchema,
			Ledger: "adm_w28_ledger", Game: "adm_w28_game", Auth: "adm_w28_auth", Report: w28ReportSchema,
			Admin: w28AdminSchema, Risk: "adm_w28_risk", Support: "adm_w28_support",
		},
	}
	handler, err := newHandler(cfg, pool)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = handler.(io.Closer).Close() })
	token := "Bearer " + adminToken

	for _, target := range []string{
		"/v1/admin/recon/withdrawals/import?tenant_id=t1",
		"/v1/admin/recon/aging?tenant_id=t1",
		"/v1/admin/recon/recovery?tenant_id=t1",
	} {
		method := http.MethodGet
		if strings.Contains(target, "/withdrawals/import") {
			method = http.MethodPost
		}
		rec := serveCommandRequest(t, handler, requestCase{method: method, target: target})
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthorized %s = %d", target, rec.Code)
		}
		rec = serveCommandRequest(t, handler, requestCase{method: method, target: target, authorization: token})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("unprivileged %s = %d %s", target, rec.Code, rec.Body.String())
		}
	}
	execCommandSQL(t, w28AdminSchema, `
		INSERT INTO role_permissions (tenant_id, role_id, permission_code)
		VALUES ('t1', 1, 'recon.import'), ('t1', 1, 'recon.view');`)

	csvBody := "channel_order_id,order_id,amount,currency,status,occurred_at\nw28-channel,w28-withdrawal,99,CNY,SUCCESS,2026-01-10T01:00:00Z\n"
	rec := serveAggregateMultipart(t, handler, "/v1/admin/recon/withdrawals/import", token, map[string]string{
		"tenant_id": "t1", "channel_id": "bank_cn_01", "biz_date": "2026-01-10", "operator_id": "attacker",
	}, "withdrawals.csv", []byte(csvBody))
	if rec.Code != http.StatusCreated {
		t.Fatalf("import = %d %s", rec.Code, rec.Body.String())
	}
	var imported struct {
		BatchID string `json:"batch_id"`
	}
	decodeCommandJSON(t, rec, &imported)
	reconPool := commandSchemaPool(t, w28ReconSchema)
	var kind, result string
	if err := reconPool.QueryRow(ctx, `SELECT b.type, e.match_result FROM recon_entries e JOIN recon_batches b ON b.id = e.batch_id WHERE e.batch_id=$1`, imported.BatchID).Scan(&kind, &result); err != nil {
		t.Fatal(err)
	}
	if kind != "withdrawal" || result != "amount_mismatch" {
		t.Fatalf("imported entry = %s/%s", kind, result)
	}
	rec = serveAggregateMultipart(t, handler, "/v1/admin/recon/withdrawals/import", token, map[string]string{
		"tenant_id": "t1", "channel_id": "bank_cn_01", "biz_date": "2026-01-10",
	}, "withdrawals.csv", []byte(csvBody))
	if rec.Code != http.StatusCreated {
		t.Fatalf("duplicate import = %d %s", rec.Code, rec.Body.String())
	}
	var duplicate struct {
		BatchID string `json:"batch_id"`
	}
	decodeCommandJSON(t, rec, &duplicate)
	if duplicate.BatchID != imported.BatchID {
		t.Fatalf("duplicate batch = %q, want %q", duplicate.BatchID, imported.BatchID)
	}
	var entryCount int
	if err := reconPool.QueryRow(ctx, `SELECT count(*) FROM recon_entries WHERE batch_id=$1`, imported.BatchID).Scan(&entryCount); err != nil || entryCount != 1 {
		t.Fatalf("duplicate import entries = %d, %v", entryCount, err)
	}
	rec = serveAggregateMultipart(t, handler, "/v1/admin/recon/withdrawals/import", token, map[string]string{
		"tenant_id": "t2", "channel_id": "bank_cn_01", "biz_date": "2026-01-10",
	}, "withdrawals.csv", []byte(csvBody))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross tenant import = %d %s", rec.Code, rec.Body.String())
	}

	asOf := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	rec = serveCommandRequest(t, handler, requestCase{method: http.MethodGet, target: "/v1/admin/recon/aging?tenant_id=t1&as_of=" + asOf, authorization: token})
	var aging []struct {
		Kind  string `json:"kind"`
		Count int    `json:"count"`
	}
	decodeCommandJSON(t, rec, &aging)
	if rec.Code != http.StatusOK || len(aging) != 1 || aging[0].Kind != "amount_mismatch" || aging[0].Count != 1 {
		t.Fatalf("aging = %d %+v %s", rec.Code, aging, rec.Body.String())
	}
	rec = serveCommandRequest(t, handler, requestCase{method: http.MethodGet, target: "/v1/admin/recon/recovery?tenant_id=t1", authorization: token})
	var recovery []struct {
		Action string `json:"action"`
	}
	decodeCommandJSON(t, rec, &recovery)
	if rec.Code != http.StatusOK || len(recovery) != 1 || !strings.Contains(recovery[0].Action, "amount") {
		t.Fatalf("recovery = %d %+v %s", rec.Code, recovery, rec.Body.String())
	}
	for _, target := range []string{
		"/v1/admin/recon/aging?tenant_id=t2",
		"/v1/admin/recon/recovery?tenant_id=t2",
	} {
		rec = serveCommandRequest(t, handler, requestCase{method: http.MethodGet, target: target, authorization: token})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("cross tenant %s = %d", target, rec.Code)
		}
	}
	rec = serveCommandRequest(t, handler, requestCase{method: http.MethodGet, target: "/v1/admin/recon/aging?tenant_id=t1&as_of=bad", authorization: token})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid as_of = %d", rec.Code)
	}
	rec = serveCommandRequest(t, handler, requestCase{method: http.MethodGet, target: "/v1/admin/recon/recovery?tenant_id=t1&limit=201", authorization: token})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid recovery limit = %d", rec.Code)
	}
	rec = serveCommandRequest(t, handler, requestCase{method: http.MethodGet, target: "/v1/admin/recon/aging", authorization: token})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing aging tenant = %d", rec.Code)
	}
	var actor string
	if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT actor FROM %q.admin_audit_logs ORDER BY id DESC LIMIT 1`, w28ReportSchema)).Scan(&actor); err != nil || actor != w28Actor {
		t.Fatalf("audit actor = %q, %v", actor, err)
	}
	for _, tc := range []struct {
		name   string
		path   string
		actor  string
		status int
	}{
		{name: "unauthorized", path: "/v1/admin/recon/aging", actor: "anonymous", status: http.StatusUnauthorized},
		{name: "forbidden", path: "/v1/admin/recon/aging", actor: w28Actor, status: http.StatusForbidden},
		{name: "import", path: "/v1/admin/recon/withdrawals/import", actor: w28Actor, status: http.StatusCreated},
		{name: "cross tenant", path: "/v1/admin/recon/aging", actor: w28Actor, status: http.StatusForbidden},
	} {
		var count int
		if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %q.admin_audit_logs WHERE path=$1 AND actor=$2 AND status_code=$3`, w28ReportSchema), tc.path, tc.actor, tc.status).Scan(&count); err != nil || count == 0 {
			t.Fatalf("audit %s count = %d, %v", tc.name, count, err)
		}
	}
	var untrustedActors int
	if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %q.admin_audit_logs WHERE actor='attacker'`, w28ReportSchema)).Scan(&untrustedActors); err != nil || untrustedActors != 0 {
		t.Fatalf("untrusted audit actors = %d, %v", untrustedActors, err)
	}
}
