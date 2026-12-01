package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"bcgame/internal/admin"
	"bcgame/internal/deposit"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"
)

// Only this test's random schema is created or dropped; no shared fixtures are reset.
func setupAddressImport(t *testing.T) (http.Handler, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	baseDSN := resolveTestDSN("postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable")
	base := mustPool(t, baseDSN)
	t.Cleanup(base.Close)
	schema := "addr_import_" + strings.ToLower(ulid.Make().String())
	ident := pgx.Identifier{schema}.Sanitize()
	if _, err := base.Exec(ctx, "CREATE SCHEMA "+ident); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := base.Exec(ctx, "DROP SCHEMA "+ident+" CASCADE"); err != nil {
			t.Errorf("cleanup schema: %v", err)
		}
	})
	pool := mustPool(t, baseDSN+"&search_path="+schema)
	t.Cleanup(pool.Close)
	applyAddressImportMigration(t, pool, "007_usdt_chain.sql")
	applyAddressImportMigration(t, pool, "009_address_import_audit.sql")
	return newHandler(deposit.NewStore(pool), nil, nil, nil, cmdAdminToken, map[string]string{
		cmdAdminToken:     "op1", // Even a shared token mapped to a permitted actor cannot import.
		cmdOperator1Token: "op1", cmdOperator2Token: "op2",
	}, nil), pool
}

func applyAddressImportMigration(t *testing.T, pool *pgxpool.Pool, name string) {
	t.Helper()
	path, err := filepath.Abs("../../db/deposit/migrations/" + name)
	if err != nil {
		t.Fatal(err)
	}
	runMigration(t, pool, path)
}

func grantAddressImport(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `INSERT INTO deposit_address_import_grants (actor, tenant_id) VALUES ('op1', 't1')`); err != nil {
		t.Fatal(err)
	}
}

func collectionAddress(t *testing.T, body string) string {
	t.Helper()
	address, err := deposit.TronHexToBase58("41" + body)
	if err != nil {
		t.Fatalf("collection address: %v", err)
	}
	return address
}

const addressImportPath = "/v1/admin/deposit-addresses"

func addressImportBody(tenant, source string, addresses ...string) string {
	body, _ := json.Marshal(map[string]any{
		"tenant_id": tenant, "chain": "trc20", "addresses": addresses,
		"source_ref": source, "operator_id": "op1",
	})
	return string(body)
}

func TestAdminDepositAddressImportDefaultsToDeny(t *testing.T) {
	h, _ := setupAddressImport(t)
	address := collectionAddress(t, strings.Repeat("11", 20))
	rec := postBodyAs(t, h, addressImportPath, addressImportBody("t1", "batch", address), cmdOperator1Token)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("ungranted operator status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
}

func TestAdminDepositAddressImportGrantIsActorAndTenantScoped(t *testing.T) {
	h, pool := setupAddressImport(t)
	grantAddressImport(t, pool)
	address := collectionAddress(t, strings.Repeat("77", 20))
	for _, tc := range []struct{ token, tenant string }{
		{cmdOperator1Token, "t2"}, {cmdOperator2Token, "t1"},
	} {
		rec := postBodyAs(t, h, addressImportPath+"?tenant_id=t1", addressImportBody(tc.tenant, "batch", address), tc.token)
		if rec.Code != http.StatusForbidden {
			t.Errorf("status = %d, want 403: %s", rec.Code, rec.Body.String())
		}
	}
	assertImportedAddressCount(t, pool, 0)
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM deposit_address_import_audits`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("audit count = %d, want 0, error=%v", count, err)
	}
}

func TestAdminDepositAddressImportRequiresBearerToken(t *testing.T) {
	h, _ := setupAddressImport(t)
	for _, token := range []string{"", "wrong-token", cmdAdminToken} {
		rec := postBodyAs(t, h, addressImportPath, `{}`, token)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("token %q status = %d, want 401", token, rec.Code)
		}
	}
	fallback := newHandler(nil, nil, nil, nil, cmdAdminToken, nil, nil)
	if rec := postBodyAs(t, fallback, addressImportPath, `{}`, cmdAdminToken); rec.Code != http.StatusUnauthorized {
		t.Errorf("shared fallback status = %d, want 401", rec.Code)
	}
}

func TestAdminDepositAddressImportDoesNotChangeNonChainAuth(t *testing.T) {
	h, _ := setupAddressImport(t)
	for _, token := range []string{cmdAdminToken, cmdOperator1Token, cmdOperator2Token} {
		req := httptest.NewRequest(http.MethodGet, "/internal/deposit-diffs", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "tenant_id is required") {
			t.Errorf("non-chain route did not reach its existing validation: %d %s", rec.Code, rec.Body.String())
		}
	}
}

func TestAdminDepositAddressImportCommitsTraceableAudit(t *testing.T) {
	h, pool := setupAddressImport(t)
	grantAddressImport(t, pool)
	ctx := context.Background()
	first := collectionAddress(t, strings.Repeat("11", 20))
	second := collectionAddress(t, strings.Repeat("22", 20))
	for _, tc := range []struct {
		source                string
		addresses, newlyAdded []string
		imported, skipped     int
	}{
		{"batch-1", []string{first}, []string{first}, 1, 0},
		{"batch-2", []string{first, second}, []string{second}, 1, 1},
		{"batch-3", []string{second}, nil, 0, 1},
	} {
		rec := postBodyAs(t, h, addressImportPath, addressImportBody("t1", tc.source, tc.addresses...), cmdOperator1Token)
		if rec.Code != http.StatusOK {
			t.Fatalf("import %s: %d %s", tc.source, rec.Code, rec.Body.String())
		}
		var response struct {
			Imported int `json:"imported"`
			Skipped  int `json:"skipped"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || response.Imported != tc.imported || response.Skipped != tc.skipped {
			t.Fatalf("response = %+v, error = %v", response, err)
		}
		var actor, tenant, chain string
		var imported, skipped int
		var addresses, newlyAdded []string
		if err := pool.QueryRow(ctx, `SELECT actor, tenant_id, chain, addresses, imported_count, skipped_count, imported_addresses
			FROM deposit_address_import_audits WHERE source_ref=$1`, tc.source).
			Scan(&actor, &tenant, &chain, &addresses, &imported, &skipped, &newlyAdded); err != nil {
			t.Fatalf("read committed audit: %v", err)
		}
		if strings.Join(newlyAdded, ",") != strings.Join(tc.newlyAdded, ",") {
			t.Fatalf("newly added = %v, want %v", newlyAdded, tc.newlyAdded)
		}
		if actor != "op1" || tenant != "t1" || chain != "trc20" || strings.Join(addresses, ",") != strings.Join(tc.addresses, ",") || imported != tc.imported || skipped != tc.skipped {
			t.Fatalf("incorrect audit: %q %q %q %v %d %d", actor, tenant, chain, addresses, imported, skipped)
		}
	}
	var sourceRef string
	var status int16
	var orderID *string
	if err := pool.QueryRow(ctx, `SELECT source_ref, status, order_id FROM deposit_addresses WHERE address=$1`, first).
		Scan(&sourceRef, &status, &orderID); err != nil || sourceRef != "batch-1" || status != 1 || orderID != nil {
		t.Fatalf("original address changed: %q %d %v, error=%v", sourceRef, status, orderID, err)
	}
}

func TestAdminDepositAddressImportRollsBackOnAuditFailure(t *testing.T) {
	h, pool := setupAddressImport(t)
	grantAddressImport(t, pool)
	if _, err := pool.Exec(context.Background(), `ALTER TABLE deposit_address_import_audits ADD CHECK (false)`); err != nil {
		t.Fatal(err)
	}
	address := collectionAddress(t, strings.Repeat("33", 20))
	rec := postBodyAs(t, h, addressImportPath, addressImportBody("t1", "batch", address), cmdOperator1Token)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	assertImportedAddressCount(t, pool, 0)
}

func TestAdminDepositAddressImportDoesNotDependOnExternalAudit(t *testing.T) {
	h, pool := setupAddressImport(t)
	grantAddressImport(t, pool)
	var err error
	h.(*handler).adminStore, err = admin.NewStore(pool, admin.Config{
		DepositSchema: "deposit", WithdrawSchema: "withdraw", GameSchema: "game",
		AuthSchema: "auth", AuditSchema: "missing_audit_" + strings.ToLower(ulid.Make().String()), AdminSchema: "admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	address := collectionAddress(t, strings.Repeat("44", 20))
	rec := postBodyAs(t, h, addressImportPath, addressImportBody("t1", "batch", address), cmdOperator1Token)
	if rec.Code != http.StatusOK {
		t.Fatalf("external audit outage affected response: %d %s", rec.Code, rec.Body.String())
	}
	assertImportedAddressCount(t, pool, 1)
}

func assertImportedAddressCount(t *testing.T, pool *pgxpool.Pool, want int) {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM deposit_addresses`).Scan(&count); err != nil || count != want {
		t.Fatalf("address count = %d, want %d, error=%v", count, want, err)
	}
}

func TestAdminDepositAddressImportValidatesPayload(t *testing.T) {
	h, pool := setupAddressImport(t)
	valid := collectionAddress(t, strings.Repeat("66", 20))
	for _, body := range []string{
		`{`, `{} {}`, `{"chain":"trc20","addresses":["` + valid + `"]}`,
		`{"tenant_id":"  ","chain":"trc20","addresses":["` + valid + `"]}`,
		`{"tenant_id":"t1","addresses":["` + valid + `"]}`,
		`{"tenant_id":"t1","chain":"erc20","addresses":["` + valid + `"]}`,
		`{"tenant_id":"t1","chain":"trc20"}`,
		addressImportBody("t1", "batch"), addressImportBody("t1", "batch", valid, "   "),
		addressImportBody("t1", "batch", "TAddr1"), addressImportBody("t1", "batch", "41"+strings.Repeat("11", 20)),
	} {
		if rec := postBodyAs(t, h, addressImportPath, body, cmdOperator1Token); rec.Code != http.StatusBadRequest {
			t.Errorf("status = %d, want 400 for %s: %s", rec.Code, body, rec.Body.String())
		}
	}
	assertImportedAddressCount(t, pool, 0)
}

func TestAdminDepositAddressImportBoundsBatchSize(t *testing.T) {
	h, pool := setupAddressImport(t)
	addresses := make([]string, 0, maxAddressImportBatch+1)
	for i := 0; i <= maxAddressImportBatch; i++ {
		addresses = append(addresses, collectionAddress(t, fmt.Sprintf("%040x", i+1)))
	}
	if rec := postBodyAs(t, h, addressImportPath, addressImportBody("t1", "batch", addresses...), cmdOperator1Token); rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized batch status = %d, want 400", rec.Code)
	}
	assertImportedAddressCount(t, pool, 0)
}
