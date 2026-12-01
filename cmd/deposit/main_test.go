package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"bcgame/internal/deposit"
	"bcgame/internal/ledger"
	"bcgame/internal/recon"

	"github.com/jackc/pgx/v5/pgxpool"
)

// resolveTestDSN lets the suite target an isolated PostgreSQL instance: when
// TEST_DATABASE_URL is set, its scheme, user, host, and database replace the
// defaults while each DSN keeps its own search_path. Without the env var the
// historical shared-instance DSNs are returned unchanged.
func resolveTestDSN(dsn string) string {
	base := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if base == "" {
		return dsn
	}
	baseURL, err := url.Parse(base)
	if err != nil || baseURL.Host == "" {
		return dsn
	}
	dsnURL, err := url.Parse(dsn)
	if err != nil {
		return dsn
	}
	dsnURL.Scheme = baseURL.Scheme
	dsnURL.User = baseURL.User
	dsnURL.Host = baseURL.Host
	dsnURL.Path = baseURL.Path
	return dsnURL.String()
}

var (
	cmdDepositDSN = resolveTestDSN("postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=deposit_cmd")
	cmdLedgerDSN  = resolveTestDSN("postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=public_deposit_cmd")
	cmdReconDSN   = resolveTestDSN("postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=recon,deposit_cmd")
)

const cmdAdminToken = "test-deposit-admin-token"
const cmdOperator1Token = "test-deposit-op1-token"
const cmdOperator2Token = "test-deposit-op2-token"
const cmdCallbackSecret = "test-callback-secret"

func setupHandler(t *testing.T) http.Handler {
	t.Helper()
	h, _ := setupHandlerWithPool(t, map[string]deposit.Adapter{})
	return h
}

func setupHandlerWithPool(t *testing.T, adapters map[string]deposit.Adapter) (http.Handler, *pgxpool.Pool) {
	t.Helper()
	depositPool := mustPool(t, cmdDepositDSN)
	ledgerPool := mustPool(t, cmdLedgerDSN)
	reconPool := mustPool(t, cmdReconDSN)
	ctx := context.Background()
	lockTx, err := reconPool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin recon schema lock: %v", err)
	}
	if _, err := lockTx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(1410065407)); err != nil {
		lockTx.Rollback(ctx)
		t.Fatalf("lock shared recon test schema: %v", err)
	}
	if _, err := reconPool.Exec(ctx, "DROP SCHEMA IF EXISTS recon CASCADE; CREATE SCHEMA recon;"); err != nil {
		lockTx.Rollback(ctx)
		t.Fatalf("reset recon schema: %v", err)
	}
	runMigration(t, reconPool, "../../db/recon/migrations/001_init.sql")

	if _, err := depositPool.Exec(ctx, "DROP SCHEMA IF EXISTS deposit_cmd CASCADE; CREATE SCHEMA deposit_cmd;"); err != nil {
		t.Fatalf("reset deposit_cmd: %v", err)
	}
	for _, name := range []string{
		"001_init.sql", "002_diffs.sql", "003_channel_metadata.sql", "004_refunds.sql",
		"005_recon_indexes.sql", "006_rg_indexes.sql", "007_usdt_chain.sql", "010_chain_readiness.sql",
	} {
		runMigration(t, depositPool, "../../db/deposit/migrations/"+name)
	}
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
		reconPool.Close()
	})
	t.Cleanup(func() {
		defer lockTx.Rollback(ctx)
		if _, err := reconPool.Exec(ctx, "DROP SCHEMA IF EXISTS recon CASCADE;"); err != nil {
			t.Errorf("cleanup recon schema: %v", err)
		}
	})
	d := deposit.NewStore(depositPool)
	verifier, err := deposit.NewCallbackVerifier(map[string]string{"ch1": cmdCallbackSecret})
	if err != nil {
		t.Fatal(err)
	}
	operators := map[string]string{
		cmdAdminToken:     "deposit-admin",
		cmdOperator1Token: "op1",
		cmdOperator2Token: "op2",
	}
	return newHandler(d, ledger.NewStore(ledgerPool), recon.NewStore(reconPool, d), adapters, cmdAdminToken, operators, verifier), depositPool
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
	return postBodyAs(t, h, path, body, cmdAdminToken)
}

func postBodyAs(t *testing.T, h http.Handler, path, body, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	if path == "/deposit-callbacks" {
		timestamp, signature := deposit.SignCallback(cmdCallbackSecret, time.Now(), []byte(body))
		req.Header.Set(deposit.CallbackTimestampHeader, timestamp)
		req.Header.Set(deposit.CallbackSignatureHeader, signature)
	}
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
	h, pool := setupHandlerWithPool(t, map[string]deposit.Adapter{})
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

// stubSweepAdapter implements deposit.Adapter for the sweep endpoint test.
type stubSweepAdapter struct {
	query func(orderID string) (deposit.QueryResult, error)
}

func (a stubSweepAdapter) QueryOrder(ctx context.Context, channelID, orderID string) (deposit.QueryResult, error) {
	return a.query(orderID)
}

func TestSweepDepositsEndpoint(t *testing.T) {
	h, pool := setupHandlerWithPool(t, map[string]deposit.Adapter{
		"ch1": stubSweepAdapter{query: func(orderID string) (deposit.QueryResult, error) {
			return deposit.QueryResult{State: deposit.ChannelOrderPaid, ChannelOrderID: "ch-sweep-1", PaidMinor: 1000}, nil
		}},
	})
	ctx := context.Background()

	rec := postBody(t, h, "/deposit-orders",
		`{"tenant_id":"t1","user_id":"u1","channel_id":"ch1","currency":"CNY","amount_minor":1000,"idempotency_key":"key-1"}`)
	var orderResp map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &orderResp)
	orderID := orderResp["order_id"]
	if orderID == "" {
		t.Fatalf("order not created: %s", rec.Body.String())
	}

	rec = postBody(t, h, "/internal/sweep-deposits", `{"limit":10}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("sweep status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var stats deposit.SweepStats
	if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil {
		t.Fatalf("decode stats: %v", err)
	}
	if stats.Paid != 1 {
		t.Fatalf("sweep stats = %+v, want paid=1", stats)
	}

	var status int16
	if err := pool.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id = $1`, orderID).Scan(&status); err != nil {
		t.Fatalf("query order: %v", err)
	}
	if status != 4 {
		t.Fatalf("order status = %d, want 4", status)
	}

	// Repeat sweep: the credited order left the scan set; empty body = defaults.
	rec = postBody(t, h, "/internal/sweep-deposits", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("second sweep status = %d, body=%s", rec.Code, rec.Body.String())
	}
	stats = deposit.SweepStats{}
	if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil {
		t.Fatalf("decode second stats: %v", err)
	}
	if stats.Scanned != 0 {
		t.Fatalf("second sweep scanned = %d, want 0", stats.Scanned)
	}
}

// keep bytes imported for potential future assertions
var _ = bytes.NewReader

func getJSON(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+cmdAdminToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestDepositDiffManualCreditFlow(t *testing.T) {
	h := setupHandler(t)

	// 下单
	rec := postBody(t, h, "/deposit-orders",
		`{"tenant_id":"t1","user_id":"u1","channel_id":"ch1","currency":"CNY","amount_minor":1000,"idempotency_key":"key-1"}`)
	var orderResp map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &orderResp)
	orderID := orderResp["order_id"]
	if orderID == "" {
		t.Fatalf("order not created: %s", rec.Body.String())
	}

	// 金额不符回调 → 挂账 + 差异池
	cb := postBody(t, h, "/deposit-callbacks",
		`{"tenant_id":"t1","channel_id":"ch1","channel_order_id":"ch-order-1","order_id":"`+orderID+`","event_type":"paid","amount_minor":999}`)
	if cb.Code != http.StatusBadRequest {
		t.Fatalf("mismatch callback status = %d, want 400", cb.Code)
	}

	// GET 待处理列表见 1 条
	listRec := getJSON(t, h, "/internal/deposit-diffs?tenant_id=t1&status=1")
	if listRec.Code != http.StatusOK {
		t.Fatalf("list status = %d, body=%s", listRec.Code, listRec.Body.String())
	}
	var diffs []deposit.Diff
	if err := json.Unmarshal(listRec.Body.Bytes(), &diffs); err != nil {
		t.Fatalf("decode diffs: %v", err)
	}
	if len(diffs) != 1 || diffs[0].Status != deposit.DiffStatusPending {
		t.Fatalf("diffs = %+v, want 1 pending", diffs)
	}
	diffID := diffs[0].ID

	// 申请补单 op1
	rec = postBodyAs(t, h, fmt.Sprintf("/internal/deposit-diffs/%d/request-credit", diffID),
		`{"tenant_id":"t1","reason":"通道流水核对一致"}`, cmdOperator1Token)
	if rec.Code != http.StatusOK {
		t.Fatalf("request status = %d, body=%s", rec.Code, rec.Body.String())
	}

	// 同人复核必须 400
	rec = postBodyAs(t, h, fmt.Sprintf("/internal/deposit-diffs/%d/approve-credit", diffID),
		`{"tenant_id":"t1","note":"self"}`, cmdOperator1Token)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("self approve status = %d, want 400", rec.Code)
	}

	// 第二位运营复核通过
	rec = postBodyAs(t, h, fmt.Sprintf("/internal/deposit-diffs/%d/approve-credit", diffID),
		`{"tenant_id":"t1","note":"双人复核通过"}`, cmdOperator2Token)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve status = %d, body=%s", rec.Code, rec.Body.String())
	}

	// GET 已关闭列表见 1 条
	closedRec := getJSON(t, h, "/internal/deposit-diffs?tenant_id=t1&status=3")
	if closedRec.Code != http.StatusOK {
		t.Fatalf("closed list status = %d, body=%s", closedRec.Code, closedRec.Body.String())
	}
	diffs = nil
	if err := json.Unmarshal(closedRec.Body.Bytes(), &diffs); err != nil {
		t.Fatalf("decode closed diffs: %v", err)
	}
	if len(diffs) != 1 || diffs[0].Status != deposit.DiffStatusClosed {
		t.Fatalf("closed diffs = %+v, want 1 closed", diffs)
	}
}

func TestDepositDiffRejectEndpoint(t *testing.T) {
	h := setupHandler(t)

	rec := postBody(t, h, "/deposit-orders",
		`{"tenant_id":"t1","user_id":"u1","channel_id":"ch1","currency":"CNY","amount_minor":1000,"idempotency_key":"key-1"}`)
	var orderResp map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &orderResp)
	orderID := orderResp["order_id"]

	postBody(t, h, "/deposit-callbacks",
		`{"tenant_id":"t1","channel_id":"ch1","channel_order_id":"ch-order-1","order_id":"`+orderID+`","event_type":"paid","amount_minor":999}`)

	listRec := getJSON(t, h, "/internal/deposit-diffs?tenant_id=t1")
	var diffs []deposit.Diff
	_ = json.Unmarshal(listRec.Body.Bytes(), &diffs)
	if len(diffs) != 1 {
		t.Fatalf("diffs = %d, want 1", len(diffs))
	}

	rec = postBodyAs(t, h, fmt.Sprintf("/internal/deposit-diffs/%d/reject", diffs[0].ID),
		`{"tenant_id":"t1","reason":"通道确认未到账"}`, cmdOperator1Token)
	if rec.Code != http.StatusOK {
		t.Fatalf("reject status = %d, body=%s", rec.Code, rec.Body.String())
	}

	closedRec := getJSON(t, h, "/internal/deposit-diffs?tenant_id=t1&status=3")
	_ = json.Unmarshal(closedRec.Body.Bytes(), &diffs)
	if len(diffs) != 1 || diffs[0].Status != deposit.DiffStatusClosed {
		t.Fatalf("closed diffs = %+v, want 1 closed", diffs)
	}
}

func TestDepositDiffEndpointsValidateInput(t *testing.T) {
	h := setupHandler(t)

	if rec := getJSON(t, h, "/internal/deposit-diffs"); rec.Code != http.StatusBadRequest {
		t.Fatalf("list without tenant status = %d, want 400", rec.Code)
	}
	if rec := getJSON(t, h, "/internal/deposit-diffs?tenant_id=t1&status=abc"); rec.Code != http.StatusBadRequest {
		t.Fatalf("list bad status = %d, want 400", rec.Code)
	}
	if rec := postBodyAs(t, h, "/internal/deposit-diffs/abc/request-credit", `{"tenant_id":"t1"}`, cmdOperator1Token); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad diff id status = %d, want 400", rec.Code)
	}
	if rec := postBody(t, h, "/internal/deposit-diffs/1/request-credit", `{"tenant_id":"t1"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown diff status = %d, want 400", rec.Code)
	}
	if rec := postBodyAs(t, h, "/internal/deposit-diffs/999/approve-credit", `{"tenant_id":"t1"}`, cmdOperator2Token); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown diff approve status = %d, want 400", rec.Code)
	}
}

func TestReconHTTPImportClassifiesAndClosesEntries(t *testing.T) {
	h, pool := setupHandlerWithPool(t, map[string]deposit.Adapter{})
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		INSERT INTO deposit_orders
			(id, tenant_id, user_id, channel_id, amount_minor, currency, status,
			 channel_order_id, idempotency_key, expires_at, paid_at)
		VALUES
			('p-match', 't1', 'u1', 'ch1', 1000, 'CNY', 4, 'ch-match', 'p-match', now(), '2026-01-10T12:00:00Z'),
			('p-mismatch', 't1', 'u1', 'ch1', 1000, 'CNY', 3, 'ch-mismatch', 'p-mismatch', now(), '2026-01-10T12:00:00Z'),
			('p-platform', 't1', 'u1', 'ch1', 200, 'CNY', 3, NULL, 'p-platform', now(), '2026-01-10T12:00:00Z')`); err != nil {
		t.Fatalf("seed paid orders: %v", err)
	}
	csvBody := "channel_order_id,merchant_order_id,amount_minor,currency,status,occurred_at,direction\n" +
		"ch-match,p-match,1000,CNY,SUCCESS,2026-01-10T12:00:00Z,in\n" +
		"ch-mismatch,p-mismatch,999,CNY,SUCCESS,2026-01-10T12:00:01Z,in\n" +
		"ch-only,,500,CNY,SUCCESS,2026-01-10T12:00:02Z,in\n"

	rec := postReconImport(t, h, csvBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("import status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var imported map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &imported); err != nil || imported["batch_id"] == "" {
		t.Fatalf("import response = %s, err=%v", rec.Body.String(), err)
	}
	batchID := imported["batch_id"]
	if rec := postReconImport(t, h, csvBody); rec.Code != http.StatusCreated {
		t.Fatalf("duplicate import status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if rec := postReconImport(t, h, csvBody+"ch-new,,1,CNY,SUCCESS,2026-01-10T12:00:03Z,in\n"); rec.Code != http.StatusBadRequest {
		t.Fatalf("changed import status = %d, want 400", rec.Code)
	}

	rec = getJSON(t, h, "/v1/admin/recon/entries?tenant_id=t1&batch_id="+batchID)
	var entries []recon.Entry
	if err := json.Unmarshal(rec.Body.Bytes(), &entries); err != nil {
		t.Fatalf("decode entries: %v", err)
	}
	counts := map[string]int{}
	var channelOnlyID int64
	for _, entry := range entries {
		counts[entry.MatchResult]++
		if entry.MatchResult == recon.MatchChannelOnly {
			channelOnlyID = entry.ID
		}
	}
	if len(entries) != 4 || counts[recon.MatchMatched] != 1 || counts[recon.MatchAmountMismatch] != 1 ||
		counts[recon.MatchChannelOnly] != 1 || counts[recon.MatchPlatformOnly] != 1 {
		t.Fatalf("entries = %+v, counts=%v", entries, counts)
	}

	rec = getJSON(t, h, "/v1/admin/recon/entries?tenant_id=t1&batch_id="+batchID+"&match_result=channel_only")
	entries = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &entries)
	if len(entries) != 1 || entries[0].ID != channelOnlyID {
		t.Fatalf("channel-only filter = %+v", entries)
	}
	close := postBodyAs(t, h, fmt.Sprintf("/v1/admin/recon/entries/%d/close", channelOnlyID),
		`{"tenant_id":"t1","resolution":"通道确认长款已处理"}`, cmdOperator1Token)
	if close.Code != http.StatusOK {
		t.Fatalf("close status = %d, body=%s", close.Code, close.Body.String())
	}
	var diffStatus int16
	if err := pool.QueryRow(ctx, `SELECT status FROM deposit_diffs WHERE type = 2`).Scan(&diffStatus); err != nil || diffStatus != deposit.DiffStatusClosed {
		t.Fatalf("linked diff status = %d, err=%v", diffStatus, err)
	}
	if rec := getJSON(t, h, "/internal/deposit-diffs/stats?tenant_id=t1"); rec.Code != http.StatusOK {
		t.Fatalf("stats status = %d, body=%s", rec.Code, rec.Body.String())
	} else {
		var stats []deposit.DiffStatusCount
		_ = json.Unmarshal(rec.Body.Bytes(), &stats)
		if len(stats) != 1 || stats[0].Status != deposit.DiffStatusClosed || stats[0].Count != 1 {
			t.Fatalf("stats = %+v, want one closed diff", stats)
		}
	}
	if rec := getJSON(t, h, "/v1/admin/recon/entries?tenant_id=t1&match_result=invalid"); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid result filter status = %d, want 400", rec.Code)
	}
}

func TestDepositDiffListAgeAndStatsEndpoints(t *testing.T) {
	h, pool := setupHandlerWithPool(t, map[string]deposit.Adapter{})
	rec := postBody(t, h, "/deposit-orders",
		`{"tenant_id":"t1","user_id":"u1","channel_id":"ch1","currency":"CNY","amount_minor":1000,"idempotency_key":"age-key"}`)
	var order map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &order)
	cb := postBody(t, h, "/deposit-callbacks",
		`{"tenant_id":"t1","channel_id":"ch1","channel_order_id":"ch-age","order_id":"`+order["order_id"]+`","event_type":"paid","amount_minor":999}`)
	if cb.Code != http.StatusBadRequest {
		t.Fatalf("mismatch callback status = %d, body=%s", cb.Code, cb.Body.String())
	}
	if _, err := pool.Exec(context.Background(), `UPDATE deposit_diffs SET created_at = '2025-01-01T00:00:00Z'`); err != nil {
		t.Fatalf("age diff: %v", err)
	}

	rec = getJSON(t, h, "/internal/deposit-diffs?tenant_id=t1&status=1&created_before=2026-01-01T00:00:00Z")
	var diffs []deposit.Diff
	if err := json.Unmarshal(rec.Body.Bytes(), &diffs); err != nil || len(diffs) != 1 {
		t.Fatalf("aged diffs = %+v, err=%v", diffs, err)
	}
	rec = getJSON(t, h, "/internal/deposit-diffs?tenant_id=t1&status=1&created_before=2024-01-01T00:00:00Z")
	diffs = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &diffs)
	if len(diffs) != 0 {
		t.Fatalf("future cutoff diffs = %+v, want none", diffs)
	}
	if rec := getJSON(t, h, "/internal/deposit-diffs?tenant_id=t1&created_before=not-a-time"); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid cutoff status = %d, want 400", rec.Code)
	}
}

func postReconImport(t *testing.T, h http.Handler, csvBody string) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for field, value := range map[string]string{
		"tenant_id": "t1", "channel_id": "ch1", "biz_date": "2026-01-10",
	} {
		if err := writer.WriteField(field, value); err != nil {
			t.Fatalf("write form field: %v", err)
		}
	}
	part, err := writer.CreateFormFile("file", "statement.csv")
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write([]byte(csvBody)); err != nil {
		t.Fatalf("write CSV: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/admin/recon/batches/import", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+cmdAdminToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestDepositDiffIgnoresBodyOperator(t *testing.T) {
	h, pool := setupHandlerWithPool(t, map[string]deposit.Adapter{})
	ctx := context.Background()
	rec := postBody(t, h, "/deposit-orders",
		`{"tenant_id":"t1","user_id":"u1","channel_id":"ch1","currency":"CNY","amount_minor":1000,"idempotency_key":"key-1"}`)
	var order map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &order)
	postBody(t, h, "/deposit-callbacks",
		`{"tenant_id":"t1","channel_id":"ch1","channel_order_id":"ch-ignore","order_id":"`+order["order_id"]+`","event_type":"paid","amount_minor":999}`)
	listRec := getJSON(t, h, "/internal/deposit-diffs?tenant_id=t1&status=1")
	var diffs []deposit.Diff
	if err := json.Unmarshal(listRec.Body.Bytes(), &diffs); err != nil || len(diffs) != 1 {
		t.Fatalf("diffs = %+v, err=%v", diffs, err)
	}
	rec = postBodyAs(t, h, fmt.Sprintf("/internal/deposit-diffs/%d/request-credit", diffs[0].ID),
		`{"tenant_id":"t1","operator_id":"attacker","reason":"核对一致"}`, cmdOperator1Token)
	if rec.Code != http.StatusOK {
		t.Fatalf("request status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var submittedBy string
	if err := pool.QueryRow(ctx, `SELECT submitted_by FROM deposit_diffs WHERE id=$1`, diffs[0].ID).Scan(&submittedBy); err != nil {
		t.Fatal(err)
	}
	if submittedBy != "op1" {
		t.Fatalf("submitted_by = %q, want authenticated op1", submittedBy)
	}
}

func TestAdminSurfacesRequireBearerToken(t *testing.T) {
	h := setupHandler(t)
	for _, path := range []string{"/internal/deposit-diffs?tenant_id=t1", "/v1/admin/recon/entries?tenant_id=t1"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s without token status=%d want 401", path, rec.Code)
		}
		req = httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer wrong-token")
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s with wrong token status=%d want 401", path, rec.Code)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/deposit-callbacks", strings.NewReader(`{"channel_id":"ch1"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("callback without signature status=%d want 401", rec.Code)
	}
}
