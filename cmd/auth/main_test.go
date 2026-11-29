package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"bcgame/internal/auth"
	"bcgame/internal/auth/kyctest"
	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	testAuthSchema   = fmt.Sprintf("w25_auth_cmd_%d", os.Getpid())
	testLedgerSchema = fmt.Sprintf("w25_auth_ledger_%d", os.Getpid())
	testAuthDSN      = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
	testLedgerDSN    = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
)

func setupHandler(t *testing.T) (http.Handler, *pgxpool.Pool) {
	t.Helper()
	h, ledgerPool, _, _ := setupHandlerWithStore(t)
	return h, ledgerPool
}

func setupHandlerWithStore(t *testing.T) (http.Handler, *pgxpool.Pool, *pgxpool.Pool, *auth.Store) {
	t.Helper()
	dsn := os.Getenv("TEST_AUTH_DATABASE_URL")
	if dsn == "" {
		dsn = testAuthDSN
	}
	poolConfig, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Skipf("postgres configuration unavailable: %v", err)
	}
	poolConfig.ConnConfig.RuntimeParams["search_path"] = testAuthSchema
	pool, err := pgxpool.NewWithConfig(context.Background(), poolConfig)
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	ctx := context.Background()
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Skipf("postgres unreachable: %v", err)
	}
	if _, err := pool.Exec(ctx, fmt.Sprintf("DROP SCHEMA IF EXISTS %s CASCADE", testAuthSchema)); err != nil {
		pool.Close()
		t.Fatalf("drop schema: %v", err)
	}
	if _, err := pool.Exec(ctx, fmt.Sprintf("CREATE SCHEMA %s", testAuthSchema)); err != nil {
		pool.Close()
		t.Fatalf("create schema: %v", err)
	}
	for _, name := range []string{"001_init.sql", "002_kyc.sql", "003_security.sql", "004_kyc_files.sql", "005_kyc_liveness.sql", "006_kyc_index_hmac.sql"} {
		migration, err := os.ReadFile("../../db/auth/migrations/" + name)
		if err != nil {
			pool.Close()
			t.Fatalf("read migration %s: %v", name, err)
		}
		if _, err := pool.Exec(ctx, string(migration)); err != nil {
			pool.Close()
			t.Fatalf("apply migration %s: %v", name, err)
		}
	}

	// Ledger lives in the public schema of the shared database.
	ledgerDSN := os.Getenv("TEST_LEDGER_DATABASE_URL")
	if ledgerDSN == "" {
		ledgerDSN = testLedgerDSN
	}
	ledgerConfig, err := pgxpool.ParseConfig(ledgerDSN)
	if err != nil {
		pool.Close()
		t.Skipf("ledger postgres configuration unavailable: %v", err)
	}
	ledgerConfig.ConnConfig.RuntimeParams["search_path"] = testLedgerSchema
	ledgerPool, err := pgxpool.NewWithConfig(context.Background(), ledgerConfig)
	if err != nil {
		pool.Close()
		t.Skipf("ledger postgres unavailable: %v", err)
	}
	if err := ledgerPool.Ping(ctx); err != nil {
		pool.Close()
		ledgerPool.Close()
		t.Skipf("ledger postgres unreachable: %v", err)
	}
	if _, err := ledgerPool.Exec(ctx, fmt.Sprintf("DROP SCHEMA IF EXISTS %s CASCADE; CREATE SCHEMA %s;", testLedgerSchema, testLedgerSchema)); err != nil {
		pool.Close()
		ledgerPool.Close()
		t.Fatalf("reset public schema: %v", err)
	}
	ledgerMigration, err := os.ReadFile("../../db/ledger/migrations/001_init.sql")
	if err != nil {
		pool.Close()
		ledgerPool.Close()
		t.Fatalf("read ledger migration: %v", err)
	}
	if _, err := ledgerPool.Exec(ctx, string(ledgerMigration)); err != nil {
		pool.Close()
		ledgerPool.Close()
		t.Fatalf("apply ledger migration: %v", err)
	}
	if _, err := ledgerPool.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1','test','CNY')`); err != nil {
		pool.Close()
		ledgerPool.Close()
		t.Fatalf("seed tenant: %v", err)
	}

	t.Cleanup(func() {
		pool.Close()
		ledgerPool.Close()
	})
	files, err := auth.NewLocalKYCFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store, err := auth.NewStoreWithFileStore(pool, files)
	if err != nil {
		t.Fatal(err)
	}
	store = store.WithLivenessChecker(auth.ManualLivenessChecker{})
	return newHandler(auth.NewService(store).WithKYCIndexKey(bytes.Repeat([]byte{0x5a}, 32)), ledger.NewStore(ledgerPool), "test-admin-token"), ledgerPool, pool, store
}

func postJSON(t *testing.T, h http.Handler, path string, body map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func loginAndGetToken(t *testing.T, h http.Handler, username string) string {
	t.Helper()
	rec := postJSON(t, h, "/login", map[string]string{"username": username, "password": "Str0ng!Passw0rd"})
	if rec.Code != http.StatusOK {
		t.Fatalf("login status=%d body=%s", rec.Code, rec.Body.String())
	}
	var response map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	return response["access_token"]
}

func postJSONWithToken(t *testing.T, h http.Handler, path string, body map[string]string, token string) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRegisterEndpoint(t *testing.T) {
	h, _ := setupHandler(t)
	rec := postJSON(t, h, "/register", map[string]string{"username": "alice", "password": "Str0ng!Passw0rd"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("register status = %d, want 201; body=%s", rec.Code, rec.Body.String())
	}
}

func TestRegisterDuplicateEndpoint(t *testing.T) {
	h, _ := setupHandler(t)
	postJSON(t, h, "/register", map[string]string{"username": "alice", "password": "Str0ng!Passw0rd"})
	rec := postJSON(t, h, "/register", map[string]string{"username": "Alice", "password": "Str0ng!Passw0rd"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate register status = %d, want 409", rec.Code)
	}
}

func TestLoginEndpoint(t *testing.T) {
	h, _ := setupHandler(t)
	postJSON(t, h, "/register", map[string]string{"username": "alice", "password": "Str0ng!Passw0rd"})

	rec := postJSON(t, h, "/login", map[string]string{"username": "alice", "password": "Str0ng!Passw0rd"})
	if rec.Code != http.StatusOK {
		t.Fatalf("login status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode login response: %v", err)
	}
	if resp["access_token"] == "" || resp["refresh_token"] == "" {
		t.Fatal("login must return access_token and refresh_token")
	}
}

func TestLoginWrongPasswordEndpoint(t *testing.T) {
	h, _ := setupHandler(t)
	postJSON(t, h, "/register", map[string]string{"username": "alice", "password": "Str0ng!Passw0rd"})

	rec := postJSON(t, h, "/login", map[string]string{"username": "alice", "password": "wrong-password"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong-password login status = %d, want 401", rec.Code)
	}
}

func TestSubmitKYCEndpoint(t *testing.T) {
	h, _ := setupHandler(t)
	reg := postJSON(t, h, "/register", map[string]string{"username": "alice", "password": "Str0ng!Passw0rd"})
	if reg.Code != http.StatusCreated {
		t.Fatalf("register status = %d, want 201", reg.Code)
	}

	token := loginAndGetToken(t, h, "alice")
	rec := postJSONWithToken(t, h, "/kyc", map[string]string{
		"doc_no": "110101199001011234", "name": "Alice",
	}, token)
	if rec.Code != http.StatusCreated {
		t.Fatalf("kyc submit status = %d, want 201; body=%s", rec.Code, rec.Body.String())
	}
}

func TestKYCStatusEndpoint(t *testing.T) {
	h, _ := setupHandler(t)
	reg := postJSON(t, h, "/register", map[string]string{"username": "alice", "password": "Str0ng!Passw0rd"})
	var regResp map[string]string
	if err := json.Unmarshal(reg.Body.Bytes(), &regResp); err != nil {
		t.Fatalf("decode register: %v", err)
	}

	token := loginAndGetToken(t, h, "alice")
	postJSONWithToken(t, h, "/kyc", map[string]string{
		"doc_no": "110101199001011234", "name": "Alice",
	}, token)

	req := httptest.NewRequest(http.MethodGet, "/kyc/"+regResp["user_id"], nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("kyc status code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]int16
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode kyc status: %v", err)
	}
	if resp["status"] != 1 {
		t.Fatalf("kyc status = %d, want 1 (pending)", resp["status"])
	}
}

func TestKYCEndpointsRequireBearerAndOwnership(t *testing.T) {
	h, _ := setupHandler(t)
	rec := postJSON(t, h, "/kyc", map[string]string{"doc_no": "doc", "name": "Alice"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous submit=%d want 401", rec.Code)
	}
	aliceID := registerAndGetUserID(t, h, "alice")
	bobID := registerAndGetUserID(t, h, "bobby")
	aliceToken := loginAndGetToken(t, h, "alice")
	req := httptest.NewRequest(http.MethodGet, "/kyc/"+bobID, nil)
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("foreign status=%d want 403", rec.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "/kyc/"+aliceID, nil)
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("own status=%d want 200", rec.Code)
	}
}

func registerAndGetUserID(t *testing.T, h http.Handler, username string) string {
	t.Helper()
	rec := postJSON(t, h, "/register", map[string]string{"username": username, "password": "Str0ng!Passw0rd"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("register status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var response map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	return response["user_id"]
}

func postInternalJSON(t *testing.T, h http.Handler, path, token string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(data))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestInternalKYCEndpointsRequireAdminToken(t *testing.T) {
	h, _, _, _ := setupHandlerWithStore(t)
	for _, path := range []string{"/internal/kyc/expire", "/internal/kyc/gc"} {
		t.Run(path, func(t *testing.T) {
			for _, token := range []string{"", "wrong-token"} {
				rec := postInternalJSON(t, h, path, token, map[string]any{"limit": 1})
				if rec.Code != http.StatusUnauthorized {
					t.Fatalf("token %q status = %d, want 401", token, rec.Code)
				}
			}
		})
	}
}

func TestInternalKYCExpireEndpointIsIdempotent(t *testing.T) {
	h, _, pool, _ := setupHandlerWithStore(t)
	ctx := context.Background()
	userID := registerAndGetUserID(t, h, "alice")
	token := loginAndGetToken(t, h, "alice")
	rec := postJSONWithToken(t, h, "/kyc", map[string]string{
		"doc_no": "110101199001011234", "name": "Alice",
	}, token)
	if rec.Code != http.StatusCreated {
		t.Fatalf("submit status = %d, body=%s", rec.Code, rec.Body.String())
	}
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := pool.Exec(ctx, `UPDATE kyc_records SET created_at = $1 WHERE user_id = $2`, now.Add(-73*time.Hour), userID); err != nil {
		t.Fatal(err)
	}
	rec = postInternalJSON(t, h, "/internal/kyc/expire", "test-admin-token", map[string]any{
		"now": now.Format(time.RFC3339), "limit": 10,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expire status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var response struct {
		Expired int `json:"expired"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || response.Expired != 1 {
		t.Fatalf("expire response = %s, %v", rec.Body.String(), err)
	}
	var status int16
	if err := pool.QueryRow(ctx, `SELECT status FROM kyc_records WHERE user_id = $1`, userID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != 4 {
		t.Fatalf("expired status = %d, want 4", status)
	}
	rec = postInternalJSON(t, h, "/internal/kyc/expire", "test-admin-token", map[string]any{"limit": 10})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"expired":0`) {
		t.Fatalf("second expire = %d, %s", rec.Code, rec.Body.String())
	}
}

func TestInternalKYCEndpointsRejectMalformedBodies(t *testing.T) {
	h, _, _, _ := setupHandlerWithStore(t)
	for _, path := range []string{"/internal/kyc/expire", "/internal/kyc/gc"} {
		for _, body := range []string{`{`, `{"limit":-1}`, `{"unknown":true}`, `{"now":"not-a-time"}`, `{} {}`} {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer test-admin-token")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s body %s status = %d, want 400", path, body, rec.Code)
			}
		}
	}
}

func TestInternalKYCGCEndpointDeletesOnlyOldOrphans(t *testing.T) {
	h, _, pool, store := setupHandlerWithStore(t)
	ctx := context.Background()
	userID := registerAndGetUserID(t, h, "alice")
	frontID, err := store.SaveKYCDocument(ctx, "t1", userID, "front", bytes.NewReader(kyctest.PNG(t)), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	orphanID, err := store.SaveKYCDocument(ctx, "t1", userID, "back", bytes.NewReader(append(kyctest.PNG(t), 0)), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM kyc_files WHERE id = $1`, orphanID); err != nil {
		t.Fatal(err)
	}
	rec := postInternalJSON(t, h, "/internal/kyc/gc", "test-admin-token", map[string]any{})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":0`) {
		t.Fatalf("default GC removed fresh file: %d, %s", rec.Code, rec.Body.String())
	}
	rec = postInternalJSON(t, h, "/internal/kyc/gc", "test-admin-token", map[string]any{
		"older_than": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "limit": 10,
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":1`) {
		t.Fatalf("GC = %d, %s", rec.Code, rec.Body.String())
	}
	reader, _, err := store.OpenKYCDocument(ctx, "t1", userID, frontID)
	if err != nil {
		t.Fatalf("referenced file was removed: %v", err)
	}
	reader.Close()
	rec = postInternalJSON(t, h, "/internal/kyc/gc", "test-admin-token", map[string]any{
		"older_than": time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339), "limit": 10,
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":0`) {
		t.Fatalf("second GC = %d, %s", rec.Code, rec.Body.String())
	}
}

func TestParseKYCPendingTTL(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  time.Duration
	}{{"", 72 * time.Hour}, {"1h", time.Hour}, {"30m", 30 * time.Minute}} {
		got, err := parseKYCPendingTTL(tc.input)
		if err != nil || got != tc.want {
			t.Fatalf("parseKYCPendingTTL(%q) = %v, %v; want %v", tc.input, got, err, tc.want)
		}
	}
	for _, input := range []string{"0s", "-1h", "nope"} {
		if _, err := parseKYCPendingTTL(input); err == nil {
			t.Fatalf("parseKYCPendingTTL(%q) accepted invalid TTL", input)
		}
	}
}

func TestRegisterCreatesLedgerAccount(t *testing.T) {
	h, ledgerPool := setupHandler(t)
	rec := postJSON(t, h, "/register", map[string]string{"username": "bobby", "password": "Str0ng!Passw0rd"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("register status = %d, want 201; body=%s", rec.Code, rec.Body.String())
	}
	var regResp map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &regResp); err != nil {
		t.Fatalf("decode register: %v", err)
	}
	var subject, currency string
	if err := ledgerPool.QueryRow(context.Background(),
		`SELECT subject, currency FROM ledger_accounts
		 WHERE tenant_id = $1 AND user_id = $2 AND owner_type = 1 AND kind = 1`,
		"t1", regResp["user_id"]).Scan(&subject, &currency); err != nil {
		t.Fatalf("ledger account not created: %v", err)
	}
	if subject != "USER_WALLET" {
		t.Fatalf("ledger subject = %q, want USER_WALLET", subject)
	}
	if currency != "CNY" {
		t.Fatalf("ledger currency = %q, want CNY", currency)
	}
}
