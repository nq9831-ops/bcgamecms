package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"bcgame/internal/admin"
	"bcgame/internal/deposit"

	"github.com/jackc/pgx/v5/pgxpool"
)

// attachAddressImportAdmin gives the handler the same admin store main builds:
// RBAC schema plus the report audit schema, so the import route can be audited.
func attachAddressImportAdmin(t *testing.T, h http.Handler, pool *pgxpool.Pool) (*pgxpool.Pool, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	adminSchema := "addr_import_admin"
	reportSchema := "addr_import_report"
	for _, schema := range []string{adminSchema, reportSchema} {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q;`, schema, schema)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE;`, schema)); err != nil {
				t.Errorf("drop %s: %v", schema, err)
			}
		})
	}
	adminPool := mustPool(t, "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path="+adminSchema)
	t.Cleanup(adminPool.Close)
	reportPool := mustPool(t, "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path="+reportSchema)
	t.Cleanup(reportPool.Close)
	runMigration(t, adminPool, "../../db/admin/migrations/001_rbac.sql")
	runMigration(t, reportPool, "../../db/report/migrations/001_admin_audit_logs.sql")
	store, err := admin.NewStore(adminPool, admin.Config{
		DepositSchema: "deposit_cmd", WithdrawSchema: "withdraw", GameSchema: "game",
		AuthSchema: "auth", AuditSchema: reportSchema, AdminSchema: adminSchema,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.(*handler).adminStore = store
	return adminPool, reportPool
}

func collectionAddress(t *testing.T, body string) string {
	t.Helper()
	address, err := deposit.TronHexToBase58("41" + body)
	if err != nil {
		t.Fatalf("collection address: %v", err)
	}
	return address
}

func TestAdminDepositAddressImportIsIdempotent(t *testing.T) {
	h, pool := setupHandlerWithPool(t, map[string]deposit.Adapter{})
	_, reportPool := attachAddressImportAdmin(t, h, pool)
	ctx := context.Background()
	first := collectionAddress(t, strings.Repeat("11", 20))
	second := collectionAddress(t, strings.Repeat("22", 20))
	third := collectionAddress(t, strings.Repeat("33", 20))

	body := fmt.Sprintf(`{"tenant_id":"t1","chain":"trc20","addresses":[%q,%q],"source_ref":"offline-batch-1"}`, first, second)
	rec := postBody(t, h, "/v1/admin/deposit-addresses", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("import status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var response struct {
		Imported int `json:"imported"`
		Skipped  int `json:"skipped"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode import response: %v", err)
	}
	if response.Imported != 2 || response.Skipped != 0 {
		t.Fatalf("import response = %+v, want imported=2 skipped=0", response)
	}
	var status int16
	var sourceRef string
	var orderID *string
	if err := pool.QueryRow(ctx, `SELECT status, source_ref, order_id FROM deposit_addresses WHERE address=$1`, first).
		Scan(&status, &sourceRef, &orderID); err != nil {
		t.Fatalf("read imported address: %v", err)
	}
	if status != 1 || sourceRef != "offline-batch-1" || orderID != nil {
		t.Fatalf("address stored status=%d ref=%q order=%v, want free/offline-batch-1/unbound", status, sourceRef, orderID)
	}

	// Re-importing the same batch plus one new address only counts the new one.
	replay := fmt.Sprintf(`{"tenant_id":"t1","chain":"trc20","addresses":[%q,%q,%q],"source_ref":"offline-batch-2"}`, first, second, third)
	rec = postBody(t, h, "/v1/admin/deposit-addresses", replay)
	if rec.Code != http.StatusOK {
		t.Fatalf("replay status = %d, body=%s", rec.Code, rec.Body.String())
	}
	response.Imported, response.Skipped = -1, -1
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode replay response: %v", err)
	}
	if response.Imported != 1 || response.Skipped != 2 {
		t.Fatalf("replay response = %+v, want imported=1 skipped=2", response)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM deposit_addresses WHERE tenant_id='t1'`).Scan(&count); err != nil {
		t.Fatalf("count addresses: %v", err)
	}
	if count != 3 {
		t.Fatalf("address count = %d, want 3", count)
	}
	// The original batch reference must survive a duplicate import.
	if err := pool.QueryRow(ctx, `SELECT source_ref FROM deposit_addresses WHERE address=$1`, first).Scan(&sourceRef); err != nil {
		t.Fatalf("read source ref: %v", err)
	}
	if sourceRef != "offline-batch-1" {
		t.Fatalf("source_ref = %q, want the original offline-batch-1", sourceRef)
	}

	var actor, path string
	var auditStatus int
	if err := reportPool.QueryRow(ctx, `SELECT actor, path, status_code FROM admin_audit_logs ORDER BY id DESC LIMIT 1`).
		Scan(&actor, &path, &auditStatus); err != nil {
		t.Fatalf("read audit row: %v", err)
	}
	if actor != "deposit-admin" || path != "/v1/admin/deposit-addresses" || auditStatus != http.StatusOK {
		t.Fatalf("audit = %q %q %d, want deposit-admin /v1/admin/deposit-addresses 200", actor, path, auditStatus)
	}
}

func TestAdminDepositAddressImportAuditsOperatorActor(t *testing.T) {
	h, pool := setupHandlerWithPool(t, map[string]deposit.Adapter{})
	_, reportPool := attachAddressImportAdmin(t, h, pool)
	address := collectionAddress(t, strings.Repeat("44", 20))
	rec := postBodyAs(t, h, "/v1/admin/deposit-addresses",
		fmt.Sprintf(`{"tenant_id":"t1","chain":"trc20","addresses":[%q],"operator_id":"attacker"}`, address), cmdOperator1Token)
	if rec.Code != http.StatusOK {
		t.Fatalf("operator import status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var actor string
	if err := reportPool.QueryRow(context.Background(), `SELECT actor FROM admin_audit_logs ORDER BY id DESC LIMIT 1`).Scan(&actor); err != nil {
		t.Fatalf("read audit actor: %v", err)
	}
	if actor != "op1" {
		t.Fatalf("audit actor = %q, want the authenticated op1", actor)
	}
}

func TestAdminDepositAddressImportRequiresBearerToken(t *testing.T) {
	h, pool := setupHandlerWithPool(t, map[string]deposit.Adapter{})
	attachAddressImportAdmin(t, h, pool)
	address := collectionAddress(t, strings.Repeat("55", 20))
	body := fmt.Sprintf(`{"tenant_id":"t1","chain":"trc20","addresses":[%q]}`, address)
	for _, token := range []string{"", "wrong-token"} {
		req := httptest.NewRequest(http.MethodPost, "/v1/admin/deposit-addresses", strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("token %q status = %d, want 401", token, rec.Code)
		}
	}
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM deposit_addresses`).Scan(&count); err != nil {
		t.Fatalf("count addresses: %v", err)
	}
	if count != 0 {
		t.Fatalf("unauthenticated import stored %d addresses, want 0", count)
	}
}

func TestAdminDepositAddressImportValidatesPayload(t *testing.T) {
	valid := collectionAddress(t, strings.Repeat("66", 20))
	tests := []struct {
		name string
		body string
	}{
		{name: "malformed JSON", body: `{`},
		{name: "trailing JSON", body: `{} {}`},
		{name: "missing tenant", body: `{"chain":"trc20","addresses":["` + valid + `"]}`},
		{name: "blank tenant", body: `{"tenant_id":"  ","chain":"trc20","addresses":["` + valid + `"]}`},
		{name: "missing chain", body: `{"tenant_id":"t1","addresses":["` + valid + `"]}`},
		{name: "unsupported chain", body: `{"tenant_id":"t1","chain":"erc20","addresses":["` + valid + `"]}`},
		{name: "missing addresses", body: `{"tenant_id":"t1","chain":"trc20"}`},
		{name: "empty addresses", body: `{"tenant_id":"t1","chain":"trc20","addresses":[]}`},
		{name: "blank address", body: `{"tenant_id":"t1","chain":"trc20","addresses":["` + valid + `","   "]}`},
		{name: "malformed address", body: `{"tenant_id":"t1","chain":"trc20","addresses":["TAddr1"]}`},
		{name: "hex address", body: `{"tenant_id":"t1","chain":"trc20","addresses":["41` + strings.Repeat("11", 20) + `"]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, pool := setupHandlerWithPool(t, map[string]deposit.Adapter{})
			attachAddressImportAdmin(t, h, pool)
			rec := postBody(t, h, "/v1/admin/deposit-addresses", tt.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, body=%s, want 400", rec.Code, rec.Body.String())
			}
			var count int
			if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM deposit_addresses`).Scan(&count); err != nil {
				t.Fatalf("count addresses: %v", err)
			}
			if count != 0 {
				t.Fatalf("rejected import stored %d addresses, want 0", count)
			}
		})
	}
}

func TestAdminDepositAddressImportBoundsBatchSize(t *testing.T) {
	h, pool := setupHandlerWithPool(t, map[string]deposit.Adapter{})
	attachAddressImportAdmin(t, h, pool)
	addresses := make([]string, 0, maxAddressImportBatch+1)
	for i := 0; i <= maxAddressImportBatch; i++ {
		addresses = append(addresses, collectionAddress(t, fmt.Sprintf("%040x", i+1)))
	}
	body, err := json.Marshal(map[string]any{
		"tenant_id": "t1", "chain": "trc20", "addresses": addresses,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := postBody(t, h, "/v1/admin/deposit-addresses", string(body))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized batch status = %d, want 400", rec.Code)
	}
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM deposit_addresses`).Scan(&count); err != nil {
		t.Fatalf("count addresses: %v", err)
	}
	if count != 0 {
		t.Fatalf("oversized batch stored %d addresses, want 0", count)
	}
}
