package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"bcgame/internal/withdraw"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestAdminPayeeVerificationReview(t *testing.T) {
	clearAdminEnv(t)
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, defaultDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	schemas := []string{"adm_payee_withdraw", "adm_payee_report", "adm_payee_admin"}
	for _, schema := range schemas {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q;`, schema, schema)); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, schema := range schemas {
			_, _ = pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE;`, schema))
		}
	})
	for _, migration := range []struct{ schema, path string }{
		{"adm_payee_withdraw", "../../db/withdraw/migrations/001_init.sql"},
		{"adm_payee_withdraw", "../../db/withdraw/migrations/002_payout.sql"},
		{"adm_payee_withdraw", "../../db/withdraw/migrations/003_payee_display.sql"},
		{"adm_payee_withdraw", "../../db/withdraw/migrations/004_payee_verifications.sql"},
		{"adm_payee_withdraw", "../../db/withdraw/migrations/005_withdraw_methods.sql"},
		{"adm_payee_withdraw", "../../db/withdraw/migrations/007_withdrawal_method_id.sql"},
		{"adm_payee_report", "../../db/report/migrations/001_admin_audit_logs.sql"},
		{"adm_payee_admin", "../../db/admin/migrations/001_rbac.sql"},
		{"adm_payee_admin", "../../db/admin/migrations/002_payee_permissions.sql"},
	} {
		applyCommandMigration(t, migration.schema, migration.path)
	}
	withdrawStore := withdraw.NewStore(mustSchemaPool(t, pool, "adm_payee_withdraw"))
	payee, err := withdrawStore.CreatePayee(ctx, "t1", "u1", "Alice", "6222000012345678", "bank")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := withdrawStore.SubmitPayeeVerification(ctx, "t1", "u1", payee.ID); err != nil {
		t.Fatal(err)
	}
	cfg := serviceConfig{
		Version: 1, ListenAddress: "127.0.0.1:18080", AdminToken: adminToken, AdminActor: "ops-payee",
		DatabaseURL: defaultDatabaseURL,
		Schemas: schemaConfig{
			Deposit: "adm_payee_deposit", Withdraw: "adm_payee_withdraw", Game: "adm_payee_game",
			Auth: "adm_payee_auth", Report: "adm_payee_report", Admin: "adm_payee_admin",
			Risk: "adm_payee_risk", Support: "adm_payee_support", Recon: "adm_payee_recon", Ledger: "adm_payee_ledger",
		},
	}
	handler, err := newHandler(cfg, pool)
	if err != nil {
		t.Fatal(err)
	}
	rec := serveCommandRequest(t, handler, requestCase{method: http.MethodGet, target: "/v1/admin/payees/verifications?tenant_id=t1&status=1", authorization: "Bearer " + adminToken})
	if rec.Code != http.StatusOK {
		t.Fatalf("list=%d %s", rec.Code, rec.Body.String())
	}
	var listed struct {
		Items []withdraw.PayeeVerification `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil || len(listed.Items) != 1 {
		t.Fatalf("listed=%+v err=%v", listed, err)
	}
	rec = serveCommandRequest(t, handler, requestCase{method: http.MethodPost, target: "/v1/admin/payees/" + payee.ID + "/review", body: `{"tenant_id":"t1","approve":true}`, authorization: "Bearer " + adminToken})
	if rec.Code != http.StatusOK {
		t.Fatalf("review=%d %s", rec.Code, rec.Body.String())
	}
	var verified bool
	if err := pool.QueryRow(ctx, `SELECT verified FROM adm_payee_withdraw.payee_accounts WHERE id=$1`, payee.ID).Scan(&verified); err != nil || !verified {
		t.Fatalf("verified=%v err=%v", verified, err)
	}
}

func mustSchemaPool(t *testing.T, source *pgxpool.Pool, schema string) *pgxpool.Pool {
	t.Helper()
	cfg := source.Config().Copy()
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}
