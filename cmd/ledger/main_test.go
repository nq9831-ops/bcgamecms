package main

import (
	"bcgame/internal/config"
	"bcgame/internal/ledger"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

const testDatabaseURL = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=public_cmd"

func testConfig(t *testing.T) config.Config {
	t.Helper()
	cfg, err := config.LoadString(`{"version":1,"listenAddress":"127.0.0.1:8081"}`)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func setupLedger(t *testing.T) (*ledger.Store, *pgxpool.Pool) {
	t.Helper()
	dsn := os.Getenv("TEST_LEDGER_CMD_DATABASE_URL")
	if dsn == "" {
		dsn = testDatabaseURL
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	ctx := context.Background()
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Skipf("postgres unreachable: %v", err)
	}
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS public_cmd CASCADE; CREATE SCHEMA public_cmd;"); err != nil {
		pool.Close()
		t.Fatalf("reset schema: %v", err)
	}
	migration, err := os.ReadFile("../../db/ledger/migrations/001_init.sql")
	if err != nil {
		pool.Close()
		t.Fatalf("read migration: %v", err)
	}
	if _, err := pool.Exec(ctx, string(migration)); err != nil {
		pool.Close()
		t.Fatalf("apply migration: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1','test','CNY')`); err != nil {
		pool.Close()
		t.Fatalf("seed tenant: %v", err)
	}
	t.Cleanup(pool.Close)
	return ledger.NewStore(pool), pool
}

func TestHealthyConfigurationServesHealth(t *testing.T) {
	cfg := testConfig(t)
	response := httptest.NewRecorder()
	newServer(cfg, nil).Handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("health status = %d", response.Code)
	}
}

func TestReadinessRequiresDatabase(t *testing.T) {
	response := httptest.NewRecorder()
	newServer(testConfig(t), nil).Handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil-store readiness = %d, want 503", response.Code)
	}
	store, _ := setupLedger(t)
	response = httptest.NewRecorder()
	newServer(testConfig(t), store).Handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("database readiness = %d, want 200", response.Code)
	}
}

func TestCreateAccountEndpointIdempotent(t *testing.T) {
	store, _ := setupLedger(t)
	srv := newServer(testConfig(t), store)

	body := `{"tenant_id":"t1","user_id":"u1","currency":"CNY"}`

	create := func() int64 {
		t.Helper()
		response := httptest.NewRecorder()
		srv.Handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/accounts", strings.NewReader(body)))
		if response.Code != http.StatusOK {
			t.Fatalf("POST /accounts status = %d, body = %s", response.Code, response.Body.String())
		}
		var out struct {
			AccountID int64 `json:"account_id"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode account_id: %v", err)
		}
		return out.AccountID
	}

	id1 := create()
	id2 := create()
	if id1 != id2 {
		t.Fatalf("POST /accounts not idempotent: %d vs %d", id1, id2)
	}
}

func TestBalanceEndpointFourBuckets(t *testing.T) {
	store, pool := setupLedger(t)
	srv := newServer(testConfig(t), store)

	create := httptest.NewRecorder()
	srv.Handler.ServeHTTP(create, httptest.NewRequest(http.MethodPost, "/accounts", strings.NewReader(`{"tenant_id":"t1","user_id":"u1","currency":"CNY"}`)))
	if create.Code != http.StatusOK {
		t.Fatalf("POST /accounts status = %d, body = %s", create.Code, create.Body.String())
	}
	var created struct {
		AccountID int64 `json:"account_id"`
	}
	if err := json.Unmarshal(create.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode account_id: %v", err)
	}

	if _, err := pool.Exec(context.Background(),
		`UPDATE account_balances SET available_minor=1, frozen_minor=2, pending_minor=3, bonus_locked_minor=4 WHERE account_id=$1`,
		created.AccountID); err != nil {
		t.Fatalf("seed balance: %v", err)
	}

	balance := httptest.NewRecorder()
	srv.Handler.ServeHTTP(balance, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/accounts/%d/balance", created.AccountID), nil))
	if balance.Code != http.StatusOK {
		t.Fatalf("GET balance status = %d, body = %s", balance.Code, balance.Body.String())
	}
	var got struct {
		Available   int64 `json:"available"`
		Frozen      int64 `json:"frozen"`
		Pending     int64 `json:"pending"`
		BonusLocked int64 `json:"bonus_locked"`
	}
	if err := json.Unmarshal(balance.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode balance: %v", err)
	}
	if got.Available != 1 || got.Frozen != 2 || got.Pending != 3 || got.BonusLocked != 4 {
		t.Fatalf("balance buckets = %d/%d/%d/%d, want 1/2/3/4", got.Available, got.Frozen, got.Pending, got.BonusLocked)
	}
}
