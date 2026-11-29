package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"bcgame/internal/admin"
	"bcgame/internal/deposit"
	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	diffDepositSchema = "adm_w26_diff_deposit"
	diffLedgerSchema  = "adm_w26_diff_ledger"
	diffReportSchema  = "adm_w26_diff_report"
)

func TestDiffCreditLifecycleUsesServerActors(t *testing.T) {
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
	for _, schema := range []string{diffDepositSchema, diffLedgerSchema, diffReportSchema} {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q`, schema, schema)); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, schema := range []string{diffDepositSchema, diffLedgerSchema, diffReportSchema} {
			_, _ = pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE`, schema))
		}
	})
	for _, migration := range []struct{ schema, path string }{
		{diffDepositSchema, "../../db/deposit/migrations/001_init.sql"},
		{diffDepositSchema, "../../db/deposit/migrations/002_diffs.sql"},
		{diffLedgerSchema, "../../db/ledger/migrations/001_init.sql"},
		{diffLedgerSchema, "../../db/ledger/migrations/002_platform_subjects.sql"},
		{diffReportSchema, "../../db/report/migrations/001_admin_audit_logs.sql"},
	} {
		applyCommandMigration(t, migration.schema, migration.path)
	}
	execCommandSQL(t, diffDepositSchema, `
		INSERT INTO payment_channels (id,tenant_id,code,type,currency,min_minor,max_minor)
		VALUES ('diff-channel','t1','diff-channel','bank','CNY',1,100000);
		INSERT INTO deposit_orders
			(id,tenant_id,user_id,channel_id,amount_minor,fee_minor,currency,status,idempotency_key,expires_at)
		VALUES ('diff-order','t1','diff-user','diff-channel',1000,10,'CNY',7,'diff-order',now()+interval '1 day');
		INSERT INTO deposit_diffs (id,tenant_id,order_id,user_id,type,diff_minor,currency,status)
		VALUES (41,'t1','diff-order','diff-user',1,100,'CNY',1);`)
	execCommandSQL(t, diffLedgerSchema, `INSERT INTO tenants (id,name,base_currency) VALUES ('t1','diff','CNY')`)

	config, err := pgxpool.ParseConfig(defaultDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.RuntimeParams["search_path"] = diffDepositSchema + "," + diffLedgerSchema
	combined, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(combined.Close)
	deposits := deposit.NewStore(combined)
	lg := ledger.NewStore(combined)
	store, err := admin.NewStore(pool, admin.Config{
		DepositSchema: diffDepositSchema, WithdrawSchema: diffDepositSchema,
		GameSchema: diffDepositSchema, AuthSchema: diffDepositSchema, AuditSchema: diffReportSchema,
	})
	if err != nil {
		t.Fatal(err)
	}
	newDiffHandler := func(actor string) http.Handler {
		aggregate := &adminAggregate{actor: actor, deposits: deposits, ledger: lg, pool: combined}
		return store.NewHandler("superadmin", actor, aggregate.registerRoutes)
	}
	maker := newDiffHandler("maker")
	checker := newDiffHandler("checker")
	post := func(handler http.Handler, action, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/admin/diffs/41/"+action, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer superadmin")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	if rec := post(maker, "request-credit", `{"tenant_id":"t1"}`); rec.Code != http.StatusNoContent && rec.Code != http.StatusOK {
		t.Fatalf("request-credit = %d %s", rec.Code, rec.Body.String())
	}
	var submittedBy string
	var status int16
	if err := combined.QueryRow(ctx, `SELECT submitted_by,status FROM deposit_diffs WHERE id=41`).Scan(&submittedBy, &status); err != nil || submittedBy != "maker" || status != 2 {
		t.Fatalf("requested diff actor=%q status=%d err=%v", submittedBy, status, err)
	}
	if rec := post(maker, "approve-credit", `{"tenant_id":"t1","operator_id":"checker"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("maker self-approval = %d %s", rec.Code, rec.Body.String())
	}
	if rec := post(checker, "approve-credit", `{"tenant_id":"t1","operator_id":"attacker"}`); rec.Code != http.StatusOK {
		t.Fatalf("checker approval = %d %s", rec.Code, rec.Body.String())
	}
	var approvedBy, resolution string
	if err := combined.QueryRow(ctx, `SELECT approved_by,resolution,status FROM deposit_diffs WHERE id=41`).Scan(&approvedBy, &resolution, &status); err != nil || approvedBy != "checker" || status != 3 {
		t.Fatalf("approved diff actor=%q status=%d err=%v", approvedBy, status, err)
	}
	var credited int64
	if err := combined.QueryRow(ctx, `SELECT credited_minor FROM deposit_orders WHERE id='diff-order'`).Scan(&credited); err != nil || credited != 990 {
		t.Fatalf("credited=%d err=%v", credited, err)
	}
	var audits []struct{ Actor, Path string }
	rows, err := pool.Query(ctx, fmt.Sprintf(`SELECT actor,path FROM %q.admin_audit_logs ORDER BY id`, diffReportSchema))
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var audit struct{ Actor, Path string }
		if err := rows.Scan(&audit.Actor, &audit.Path); err != nil {
			t.Fatal(err)
		}
		audits = append(audits, audit)
	}
	rows.Close()
	if len(audits) != 3 || audits[0].Actor != "maker" || audits[2].Actor != "checker" {
		t.Fatalf("audits = %+v", audits)
	}
}

func TestDiffRejectAndCloseValidation(t *testing.T) {
	clearAdminEnv(t)
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, defaultDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q`, diffDepositSchema, diffDepositSchema)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE`, diffDepositSchema))
	})
	for _, path := range []string{"../../db/deposit/migrations/001_init.sql", "../../db/deposit/migrations/002_diffs.sql"} {
		applyCommandMigration(t, diffDepositSchema, path)
	}
	execCommandSQL(t, diffDepositSchema, `
		INSERT INTO deposit_diffs (id,tenant_id,type,diff_minor,status) VALUES
		(51,'t1',2,-100,1),(52,'t1',2,-200,1),(53,'t2',2,-300,1);`)
	deposits := deposit.NewStore(commandSchemaPool(t, diffDepositSchema))
	aggregate := &adminAggregate{actor: "closer", deposits: deposits, pool: commandSchemaPool(t, diffDepositSchema)}
	mux := http.NewServeMux()
	aggregate.registerRoutes(mux)
	handler := admin.Authenticate("superadmin", "closer", mux)
	post := func(id int, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/v1/admin/diffs/%d/reject", id), strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer superadmin")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	if rec := post(51, `{"tenant_id":"t1"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing reason = %d", rec.Code)
	}
	if rec := post(51, `{"tenant_id":"t1","reason":"duplicate channel record"}`); rec.Code != http.StatusOK {
		t.Fatalf("reject = %d %s", rec.Code, rec.Body.String())
	}
	if rec := post(52, `{"tenant_id":"t2","reason":"cross tenant"}`); rec.Code == http.StatusOK {
		t.Fatal("cross-tenant reject succeeded")
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/admin/diffs/52/close", strings.NewReader(`{"tenant_id":"t1","resolution":"verified with channel"}`))
	req.Header.Set("Authorization", "Bearer superadmin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("close = %d %s", rec.Code, rec.Body.String())
	}
	var count int
	if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %q.deposit_diffs WHERE id IN (51,52) AND status=3`, diffDepositSchema)).Scan(&count); err != nil || count != 2 {
		t.Fatalf("closed count=%d err=%v", count, err)
	}
}
