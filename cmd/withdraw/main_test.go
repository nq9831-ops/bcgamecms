package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"bcgame/internal/ledger"
	"bcgame/internal/withdraw"

	"github.com/jackc/pgx/v5/pgxpool"
)

const cmdWithdrawDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=withdraw_cmd"
const cmdWithdrawLedgerDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=public_withdraw_cmd"

func setupHandler(t *testing.T) http.Handler {
	t.Helper()
	wp := mustPool(t, cmdWithdrawDSN)
	lp := mustPool(t, cmdWithdrawLedgerDSN)
	ctx := context.Background()

	if _, err := wp.Exec(ctx, "DROP SCHEMA IF EXISTS withdraw_cmd CASCADE; CREATE SCHEMA withdraw_cmd;"); err != nil {
		t.Fatalf("reset withdraw_cmd: %v", err)
	}
	runMigration(t, wp, "../../db/withdraw/migrations/001_init.sql")
	if _, err := wp.Exec(ctx, `
		INSERT INTO payee_accounts (id, tenant_id, user_id, name_hash, account_no_hash, verified)
		VALUES ('payee-1', 't1', 'u1', 'alice', 'acct-1', true)`); err != nil {
		t.Fatalf("seed payee: %v", err)
	}

	if _, err := lp.Exec(ctx, "DROP SCHEMA IF EXISTS public_withdraw_cmd CASCADE; CREATE SCHEMA public_withdraw_cmd;"); err != nil {
		t.Fatalf("reset ledger schema: %v", err)
	}
	runMigration(t, lp, "../../db/ledger/migrations/001_init.sql")
	if _, err := lp.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1','test','CNY')`); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	// seed user wallet with balance
	lg := ledger.NewStore(lp)
	walletID, err := lg.CreateAccount(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatalf("wallet: %v", err)
	}
	transitID, err := lg.EnsurePlatformAccount(ctx, "t1", "CHANNEL_IN_TRANSIT", "CNY")
	if err != nil {
		t.Fatalf("transit: %v", err)
	}
	if _, err := lg.Post(ctx, ledger.PostParams{
		TenantID: "t1", JournalNo: "seed:u1", BizType: "adjust", BizRef: "u1", Currency: "CNY",
		OperatorType: 1, OperatorID: "test",
		Entries: []ledger.Entry{
			{AccountID: transitID, Bucket: 1, Direction: "D", Amount: 10000},
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: 10000},
		},
	}); err != nil {
		t.Fatalf("seed balance: %v", err)
	}

	t.Cleanup(func() { wp.Close(); lp.Close() })
	return newHandler(withdraw.NewStore(wp), lg)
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

func TestCreateWithdrawalEndpoint(t *testing.T) {
	h := setupHandler(t)
	body := `{"tenant_id":"t1","user_id":"u1","payee_id":"payee-1","currency":"CNY","amount_minor":1000,"fee_minor":0,"idempotency_key":"w-key-1"}`

	rec := postBody(t, h, "/withdraw-orders", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var r1 map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &r1)

	rec2 := postBody(t, h, "/withdraw-orders", body)
	var r2 map[string]string
	_ = json.Unmarshal(rec2.Body.Bytes(), &r2)
	if r1["order_id"] != r2["order_id"] {
		t.Fatalf("idempotent mismatch: %s vs %s", r1["order_id"], r2["order_id"])
	}
}

func TestRejectWithdrawalEndpoint(t *testing.T) {
	h := setupHandler(t)
	body := `{"tenant_id":"t1","user_id":"u1","payee_id":"payee-1","currency":"CNY","amount_minor":1000,"fee_minor":0,"idempotency_key":"w-key-1"}`
	rec := postBody(t, h, "/withdraw-orders", body)
	var r map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &r)

	rej := postBody(t, h, "/withdraw-orders/"+r["order_id"]+"/reject", `{"tenant_id":"t1","reject_code":"WDR_REJECTED"}`)
	if rej.Code != http.StatusOK {
		t.Fatalf("reject status = %d, body=%s", rej.Code, rej.Body.String())
	}
}
