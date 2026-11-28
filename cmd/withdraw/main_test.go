package main

import (
	"context"
	"encoding/json"
	"fmt"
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
const cmdWithdrawAdminToken = "test-withdraw-admin-token"

func setupHandler(t *testing.T) http.Handler {
	t.Helper()
	h, _, _ := setupHandlerWithAdapters(t, map[string]withdraw.PayoutAdapter{})
	return h
}

func setupHandlerWithAdapters(t *testing.T, adapters map[string]withdraw.PayoutAdapter) (http.Handler, *pgxpool.Pool, *ledger.Store) {
	t.Helper()
	wp := mustPool(t, cmdWithdrawDSN)
	lp := mustPool(t, cmdWithdrawLedgerDSN)
	ctx := context.Background()

	if _, err := wp.Exec(ctx, "DROP SCHEMA IF EXISTS withdraw_cmd CASCADE; CREATE SCHEMA withdraw_cmd;"); err != nil {
		t.Fatalf("reset withdraw_cmd: %v", err)
	}
	runMigration(t, wp, "../../db/withdraw/migrations/001_init.sql")
	runMigration(t, wp, "../../db/withdraw/migrations/002_payout.sql")
	runMigration(t, wp, "../../db/withdraw/migrations/003_payee_display.sql")
	if _, err := wp.Exec(ctx, `
		INSERT INTO payee_accounts (id, tenant_id, user_id, name_hash, account_no_hash, verified)
		VALUES ('payee-1', 't1', 'u1', 'alice', 'acct-1', true)`); err != nil {
		t.Fatalf("seed payee: %v", err)
	}

	if _, err := lp.Exec(ctx, "DROP SCHEMA IF EXISTS public_withdraw_cmd CASCADE; CREATE SCHEMA public_withdraw_cmd;"); err != nil {
		t.Fatalf("reset ledger schema: %v", err)
	}
	runMigration(t, lp, "../../db/ledger/migrations/001_init.sql")
	runMigration(t, lp, "../../db/ledger/migrations/002_platform_subjects.sql")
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
	return newHandler(withdraw.NewStore(wp), lg, adapters, cmdWithdrawAdminToken), wp, lg
}

func mustPool(t *testing.T, dsn string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatalf("postgres unavailable: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		pool.Close()
		t.Fatalf("postgres unreachable: %v", err)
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
	req.Header.Set("Authorization", "Bearer "+cmdWithdrawAdminToken)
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

func TestWithdrawalReviewPayoutAndQueryEndpoints(t *testing.T) {
	adapter := &httpPayoutAdapter{
		submitResult: withdraw.PayoutResult{Status: withdraw.PayoutPending},
		queryResult:  withdraw.PayoutResult{Status: withdraw.PayoutSucceeded, Reference: "http-ref"},
	}
	h, pool, _ := setupHandlerWithAdapters(t, map[string]withdraw.PayoutAdapter{"bank": adapter})
	rec := postBody(t, h, "/withdraw-orders",
		`{"tenant_id":"t1","user_id":"u1","payee_id":"payee-1","currency":"CNY","amount_minor":1000,"fee_minor":20,"idempotency_key":"http-payout"}`)
	var order map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &order)
	orderID := order["order_id"]
	if orderID == "" {
		t.Fatalf("order not created: %s", rec.Body.String())
	}
	rec = postBody(t, h, "/v1/admin/withdrawals/"+orderID+"/approve",
		`{"tenant_id":"t1","operator_id":"reviewer","reason_code":"KYC_OK"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve status = %d, body=%s", rec.Code, rec.Body.String())
	}
	rec = postBody(t, h, "/v1/admin/withdrawals/"+orderID+"/payout",
		`{"tenant_id":"t1","channel":"bank","operator_id":"payer"}`)
	var started withdraw.PayoutAttempt
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil || rec.Code != http.StatusOK || started.Status != withdraw.PayoutPending {
		t.Fatalf("payout status = %d, attempt=%+v, err=%v, body=%s", rec.Code, started, err, rec.Body.String())
	}
	if len(adapter.requests) != 1 || adapter.requests[0].AmountMinor != 980 ||
		adapter.requests[0].IdempotencyKey != "withdraw-payout:"+orderID+":1" {
		t.Fatalf("payout requests = %+v", adapter.requests)
	}
	rec = getWithdrawalPayout(t, h, orderID, "t1", "bank", "payer")
	var confirmed withdraw.PayoutAttempt
	if err := json.Unmarshal(rec.Body.Bytes(), &confirmed); err != nil || rec.Code != http.StatusOK || confirmed.Status != withdraw.PayoutSucceeded {
		t.Fatalf("query status = %d, attempt=%+v, err=%v, body=%s", rec.Code, confirmed, err, rec.Body.String())
	}
	if adapter.queryCalls != 1 || confirmed.Reference != "http-ref" {
		t.Fatalf("query calls=%d attempt=%+v", adapter.queryCalls, confirmed)
	}
	var status int16
	if err := pool.QueryRow(context.Background(), `SELECT status FROM withdrawal_orders WHERE id = $1`, orderID).Scan(&status); err != nil || status != 5 {
		t.Fatalf("order status = %d, err=%v", status, err)
	}
	if rec := getWithdrawalPayout(t, h, orderID, "t1", "bank", "payer"); rec.Code != http.StatusOK || adapter.queryCalls != 1 {
		t.Fatalf("repeat query status=%d calls=%d body=%s", rec.Code, adapter.queryCalls, rec.Body.String())
	}
	if rec := getWithdrawalPayout(t, h, orderID, "t1", "", "payer"); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing channel status = %d, want 400", rec.Code)
	}
}

func TestWithdrawalPayoutEndpointDefinitiveFailureRefunds(t *testing.T) {
	adapter := &httpPayoutAdapter{submitResult: withdraw.PayoutResult{
		Status: withdraw.PayoutFailed, ErrorCode: "ACCOUNT_CLOSED",
	}}
	h, pool, _ := setupHandlerWithAdapters(t, map[string]withdraw.PayoutAdapter{"bank": adapter})
	rec := postBody(t, h, "/withdraw-orders",
		`{"tenant_id":"t1","user_id":"u1","payee_id":"payee-1","currency":"CNY","amount_minor":1000,"fee_minor":0,"idempotency_key":"http-fail"}`)
	var order map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &order)
	orderID := order["order_id"]
	if rec := postBody(t, h, "/v1/admin/withdrawals/"+orderID+"/approve", `{"tenant_id":"t1","operator_id":"reviewer"}`); rec.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body.String())
	}
	rec = postBody(t, h, "/v1/admin/withdrawals/"+orderID+"/payout", `{"tenant_id":"t1","channel":"bank","operator_id":"payer"}`)
	var attempt withdraw.PayoutAttempt
	_ = json.Unmarshal(rec.Body.Bytes(), &attempt)
	if rec.Code != http.StatusOK || attempt.Status != withdraw.PayoutFailed {
		t.Fatalf("payout failure status=%d attempt=%+v body=%s", rec.Code, attempt, rec.Body.String())
	}
	var status int16
	if err := pool.QueryRow(context.Background(), `SELECT status FROM withdrawal_orders WHERE id = $1`, orderID).Scan(&status); err != nil || status != 7 {
		t.Fatalf("order status = %d, err=%v, want 7", status, err)
	}
}

func TestAdminSurfacesRequireBearerToken(t *testing.T) {
	h := setupHandler(t)
	rec := getWithdrawalPayoutWithoutToken(t, h, "any-order")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("payout query without token = %d, want 401", rec.Code)
	}
	req := httptest.NewRequest(http.MethodPost, "/withdraw-orders/any-order/reject", strings.NewReader(`{"tenant_id":"t1"}`))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("reject without token = %d, want 401", rec.Code)
	}
	req = httptest.NewRequest(http.MethodPost, "/v1/admin/withdrawals/any-order/approve",
		strings.NewReader(`{"tenant_id":"t1","operator_id":"reviewer"}`))
	req.Header.Set("Authorization", "Bearer wrong-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("approve with wrong token = %d, want 401", rec.Code)
	}
	// The user-facing order endpoint stays open.
	rec = postBodyWithoutAuth(t, h, "/withdraw-orders", `not json`)
	if rec.Code == http.StatusUnauthorized {
		t.Fatalf("public order endpoint should not require auth, got 401")
	}
}

func getWithdrawalPayoutWithoutToken(t *testing.T, h http.Handler, orderID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/v1/admin/withdrawals/"+orderID+"/payout?tenant_id=t1&channel=sandbox&operator_id=ops", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func postBodyWithoutAuth(t *testing.T, h http.Handler, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestPayoutAdaptersFromEnv(t *testing.T) {
	env := func(values map[string]string) func(string) string {
		return func(key string) string { return values[key] }
	}
	adapters, err := payoutAdaptersFromEnv(env(nil))
	if err != nil || len(adapters) != 1 || adapters["sandbox"] == nil {
		t.Fatalf("default adapters = %v, err=%v", adapters, err)
	}
	adapters, err = payoutAdaptersFromEnv(env(map[string]string{"PAYOUT_CHANNELS": " sandbox , sandbox "}))
	if err != nil || len(adapters) != 1 {
		t.Fatalf("deduped adapters = %v, err=%v", adapters, err)
	}
	if _, err := payoutAdaptersFromEnv(env(map[string]string{"PAYOUT_CHANNELS": "sandbox,acme"})); err == nil {
		t.Fatal("unknown channel must fail fast")
	}
	if _, err := payoutAdaptersFromEnv(env(map[string]string{"PAYOUT_CHANNELS": " , "})); err == nil {
		t.Fatal("empty channel list must fail")
	}
}

func TestSandboxPayoutFlowEndToEnd(t *testing.T) {
	h, pool, _ := setupHandlerWithAdapters(t, map[string]withdraw.PayoutAdapter{"sandbox": withdraw.SandboxAdapter{}})
	rec := postBody(t, h, "/withdraw-orders",
		`{"tenant_id":"t1","user_id":"u1","payee_id":"payee-1","currency":"CNY","amount_minor":1000,"fee_minor":20,"idempotency_key":"sandbox-payout"}`)
	var order map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &order)
	orderID := order["order_id"]
	if orderID == "" {
		t.Fatalf("order not created: %s", rec.Body.String())
	}
	if rec := postBody(t, h, "/v1/admin/withdrawals/"+orderID+"/approve",
		`{"tenant_id":"t1","operator_id":"reviewer"}`); rec.Code != http.StatusOK {
		t.Fatalf("approve status = %d, body=%s", rec.Code, rec.Body.String())
	}
	rec = postBody(t, h, "/v1/admin/withdrawals/"+orderID+"/payout",
		`{"tenant_id":"t1","channel":"sandbox","operator_id":"payer"}`)
	var started withdraw.PayoutAttempt
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("payout status = %d, err=%v, body=%s", rec.Code, err, rec.Body.String())
	}
	if started.Status != withdraw.PayoutSucceeded || started.Reference != "sandbox:withdraw-payout:"+orderID+":1" {
		t.Fatalf("sandbox attempt = %+v", started)
	}
	var status int16
	if err := pool.QueryRow(context.Background(), `SELECT status FROM withdrawal_orders WHERE id = $1`, orderID).Scan(&status); err != nil || status != 4 {
		t.Fatalf("order status after submit = %d, err=%v, want 4", status, err)
	}
	rec = getWithdrawalPayout(t, h, orderID, "t1", "sandbox", "payer")
	var confirmed withdraw.PayoutAttempt
	if err := json.Unmarshal(rec.Body.Bytes(), &confirmed); err != nil || rec.Code != http.StatusOK || confirmed.Status != withdraw.PayoutSucceeded {
		t.Fatalf("query status = %d, attempt=%+v, err=%v, body=%s", rec.Code, confirmed, err, rec.Body.String())
	}
	if err := pool.QueryRow(context.Background(), `SELECT status FROM withdrawal_orders WHERE id = $1`, orderID).Scan(&status); err != nil || status != 5 {
		t.Fatalf("order status after confirm = %d, err=%v, want 5", status, err)
	}
	var available, frozen int64
	if err := pool.QueryRow(context.Background(), `
		SELECT b.available_minor, b.frozen_minor FROM public_withdraw_cmd.account_balances b
		JOIN public_withdraw_cmd.ledger_accounts a ON a.id = b.account_id
		WHERE a.tenant_id = 't1' AND a.user_id = 'u1' AND a.currency = 'CNY'`).Scan(&available, &frozen); err != nil {
		t.Fatalf("wallet balances: %v", err)
	}
	if available != 9000 || frozen != 0 {
		t.Fatalf("wallet balances available=%d frozen=%d, want 9000/0", available, frozen)
	}
	if rec := getWithdrawalPayout(t, h, orderID, "t1", "sandbox", "payer"); rec.Code != http.StatusOK {
		t.Fatalf("repeat confirm status = %d, body=%s", rec.Code, rec.Body.String())
	}
}

type httpPayoutAdapter struct {
	submitResult withdraw.PayoutResult
	queryResult  withdraw.PayoutResult
	requests     []withdraw.PayoutRequest
	queryCalls   int
}

func (a *httpPayoutAdapter) Submit(_ context.Context, in withdraw.PayoutRequest) (withdraw.PayoutResult, error) {
	a.requests = append(a.requests, in)
	return a.submitResult, nil
}

func (a *httpPayoutAdapter) Query(_ context.Context, _ withdraw.PayoutRequest) (withdraw.PayoutResult, error) {
	a.queryCalls++
	return a.queryResult, nil
}

func getWithdrawalPayout(t *testing.T, h http.Handler, orderID, tenantID, channel, operatorID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/v1/admin/withdrawals/%s/payout", orderID), nil)
	req.Header.Set("Authorization", "Bearer "+cmdWithdrawAdminToken)
	query := req.URL.Query()
	query.Set("tenant_id", tenantID)
	query.Set("channel", channel)
	query.Set("operator_id", operatorID)
	req.URL.RawQuery = query.Encode()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}
