package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"bcgame/internal/deposit"
	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5/pgxpool"
)

const cmdDepositDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=deposit_cmd"
const cmdLedgerDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=public_deposit_cmd"

func setupHandler(t *testing.T) http.Handler {
	t.Helper()
	h, _ := setupHandlerWithPool(t)
	return h
}

func setupHandlerWithPool(t *testing.T) (http.Handler, *pgxpool.Pool) {
	t.Helper()
	depositPool := mustPool(t, cmdDepositDSN)
	ledgerPool := mustPool(t, cmdLedgerDSN)
	ctx := context.Background()

	if _, err := depositPool.Exec(ctx, "DROP SCHEMA IF EXISTS deposit_cmd CASCADE; CREATE SCHEMA deposit_cmd;"); err != nil {
		t.Fatalf("reset deposit_cmd: %v", err)
	}
	runMigration(t, depositPool, "../../db/deposit/migrations/001_init.sql")
	if _, err := depositPool.Exec(ctx, `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
		VALUES ('ch1', 't1', 'bank_cn_01', 'bank', 'CNY', 1, 1000000)`); err != nil {
		t.Fatalf("seed channel: %v", err)
	}

	if _, err := ledgerPool.Exec(ctx, "DROP SCHEMA IF EXISTS public_deposit_cmd CASCADE; CREATE SCHEMA public_deposit_cmd;"); err != nil {
		t.Fatalf("reset public_cmd: %v", err)
	}
	runMigration(t, ledgerPool, "../../db/ledger/migrations/001_init.sql")
	if _, err := ledgerPool.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1','test','CNY')`); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}

	t.Cleanup(func() {
		depositPool.Close()
		ledgerPool.Close()
	})
	return newHandler(deposit.NewStore(depositPool), ledger.NewStore(ledgerPool)), depositPool
}

func mustPool(t *testing.T, dsn string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		pool.Close()
		t.Skipf("postgres unreachable: %v", err)
	}
	return pool
}

func runMigration(t *testing.T, pool *pgxpool.Pool, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read migration %s: %v", path, err)
	}
	if _, err := pool.Exec(context.Background(), string(b)); err != nil {
		t.Fatalf("apply migration %s: %v", path, err)
	}
}

func postBody(t *testing.T, h http.Handler, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestCreateOrderEndpointIdempotent(t *testing.T) {
	h := setupHandler(t)
	body := `{"tenant_id":"t1","user_id":"u1","channel_id":"ch1","currency":"CNY","amount_minor":1000,"idempotency_key":"key-1"}`

	rec1 := postBody(t, h, "/deposit-orders", body)
	if rec1.Code != http.StatusCreated {
		t.Fatalf("first order status = %d, body=%s", rec1.Code, rec1.Body.String())
	}
	var r1 map[string]string
	_ = json.Unmarshal(rec1.Body.Bytes(), &r1)

	rec2 := postBody(t, h, "/deposit-orders", body)
	if rec2.Code != http.StatusCreated {
		t.Fatalf("second order status = %d, body=%s", rec2.Code, rec2.Body.String())
	}
	var r2 map[string]string
	_ = json.Unmarshal(rec2.Body.Bytes(), &r2)

	if r1["order_id"] != r2["order_id"] {
		t.Fatalf("idempotent order mismatch: %s vs %s", r1["order_id"], r2["order_id"])
	}
}

func TestProcessCallbackEndpoint(t *testing.T) {
	h := setupHandler(t)
	orderBody := `{"tenant_id":"t1","user_id":"u1","channel_id":"ch1","currency":"CNY","amount_minor":1000,"idempotency_key":"key-1"}`
	rec := postBody(t, h, "/deposit-orders", orderBody)
	var orderResp map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &orderResp)
	orderID := orderResp["order_id"]

	cbBody := `{"tenant_id":"t1","channel_id":"ch1","channel_order_id":"ch-order-1","order_id":"` + orderID + `","event_type":"paid","amount_minor":1000}`
	cb := postBody(t, h, "/deposit-callbacks", cbBody)
	if cb.Code != http.StatusOK {
		t.Fatalf("callback status = %d, body=%s", cb.Code, cb.Body.String())
	}

	// duplicate callback must still return 200 (idempotent)
	cb2 := postBody(t, h, "/deposit-callbacks", cbBody)
	if cb2.Code != http.StatusOK {
		t.Fatalf("duplicate callback status = %d, body=%s", cb2.Code, cb2.Body.String())
	}
}

func TestRetryUncreditedEndpoint(t *testing.T) {
	h, pool := setupHandlerWithPool(t)
	ctx := context.Background()

	rec := postBody(t, h, "/deposit-orders",
		`{"tenant_id":"t1","user_id":"u1","channel_id":"ch1","currency":"CNY","amount_minor":1000,"idempotency_key":"key-1"}`)
	var orderResp map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &orderResp)
	orderID := orderResp["order_id"]
	if orderID == "" {
		t.Fatalf("order not created: %s", rec.Body.String())
	}

	// Simulate the 已支付未入账 state left by a ledger outage.
	if _, err := pool.Exec(ctx, `UPDATE deposit_orders SET status = 3, paid_at = now() WHERE id = $1`, orderID); err != nil {
		t.Fatalf("mark paid: %v", err)
	}

	rec = postBody(t, h, "/internal/retry-uncredited", `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("retry status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["scanned"] != float64(1) || resp["credited"] != float64(1) {
		t.Fatalf("retry resp = %v, want scanned=1 credited=1", resp)
	}

	var status int16
	if err := pool.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id = $1`, orderID).Scan(&status); err != nil {
		t.Fatalf("query order: %v", err)
	}
	if status != 4 {
		t.Fatalf("status = %d, want 4", status)
	}

	// Second sweep has nothing to do.
	rec = postBody(t, h, "/internal/retry-uncredited", `{}`)
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["scanned"] != float64(0) || resp["credited"] != float64(0) {
		t.Fatalf("second sweep resp = %v, want 0/0", resp)
	}
}

// keep bytes imported for potential future assertions
var _ = bytes.NewReader
