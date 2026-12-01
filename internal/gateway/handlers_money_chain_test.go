package gateway

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"bcgame/internal/deposit"
	"bcgame/internal/responsible"
)

// seedChainChannel adds the chain tables and the USDT collection channel to the
// gateway's deposit schema. The channel row is operator configuration, exactly
// as in production.
func (e *testEnv) seedChainChannel(t *testing.T) {
	t.Helper()
	applyMigrations(t, e.ctx, e.depositPool, "../../db/deposit/migrations/007_usdt_chain.sql")
	if _, err := e.depositPool.Exec(e.ctx, `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
		VALUES ('usdt_trc20', 't1', 'usdt_trc20', 'crypto', 'USDT', 1, 1000000000)`); err != nil {
		t.Fatalf("seed crypto channel: %v", err)
	}
}

// importCollectionAddress loads one offline-generated address into the pool and
// returns its public base58 form.
func (e *testEnv) importCollectionAddress(t *testing.T, body string) string {
	t.Helper()
	address, err := deposit.TronHexToBase58("41" + body)
	if err != nil {
		t.Fatalf("collection address: %v", err)
	}
	if _, err := e.server.deposit.ImportAddresses(e.ctx, "t1", deposit.ChainTRC20, []string{address}, "batch-1"); err != nil {
		t.Fatalf("import address: %v", err)
	}
	return address
}

func TestCreateThirdPartyCryptoUsesOrdinaryDepositPath(t *testing.T) {
	env := newTestEnv(t, testConfig())
	env.seedChainChannel(t)
	env.importCollectionAddress(t, strings.Repeat("55", 20))
	if _, err := env.depositPool.Exec(env.ctx, `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
		VALUES ('crypto_provider', 't1', 'crypto_provider', 'crypto', 'USDT', 1, 1000000000)`); err != nil {
		t.Fatal(err)
	}
	token, _ := env.registerAndLogin(t, "thirdpartycrypto", "password-123")
	rec := env.request(t, http.MethodPost, "/v1/deposits",
		map[string]any{"channel_id": "crypto_provider", "currency": "USDT", "amount_minor": 1000000},
		token, map[string]string{"Idempotency-Key": "third-party-crypto"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("third-party crypto status = %d: %s", rec.Code, rec.Body.String())
	}
	data := decodeData(t, rec)
	for _, key := range []string{"pay_address", "chain", "pay_amount_minor"} {
		if _, present := data[key]; present {
			t.Fatalf("third-party crypto response contains %s: %s", key, rec.Body.String())
		}
	}
	var bound int
	if err := env.depositPool.QueryRow(env.ctx, `SELECT count(*) FROM deposit_addresses WHERE order_id IS NOT NULL`).Scan(&bound); err != nil || bound != 0 {
		t.Fatalf("bound addresses = %d, err = %v; want 0", bound, err)
	}
}

func TestCreateChainDepositRequiresReadiness(t *testing.T) {
	env := newTestEnv(t, testConfig())
	env.seedChainChannel(t)
	env.importCollectionAddress(t, strings.Repeat("66", 20))
	token, _ := env.registerAndLogin(t, "chainnotready", "password-123")
	rec := env.request(t, http.MethodPost, "/v1/deposits",
		map[string]any{"channel_id": "usdt_trc20", "currency": "USDT", "amount_minor": 1000000},
		token, map[string]string{"Idempotency-Key": "chain-not-ready"})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured self-collection status = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := env.request(t, http.MethodGet, "/v1/payment/channels?currency=USDT", nil, token, nil); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "usdt_trc20") {
		t.Fatalf("unavailable self-collection is still advertised: %d %s", rec.Code, rec.Body.String())
	}
	var count int
	if err := env.depositPool.QueryRow(env.ctx, `SELECT count(*) FROM deposit_orders`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("orders = %d, err = %v; want 0", count, err)
	}
}

func TestGatewayDepositStoreReturnsBoundAddress(t *testing.T) {
	env := newTestEnv(t, testConfig())
	env.seedChainChannel(t)
	address := env.importCollectionAddress(t, strings.Repeat("11", 20))
	_, userID := env.registerAndLogin(t, "chainplayer", "password-123")

	orderID, boundAddress, err := env.server.deposit.CreateChainDepositOrder(env.ctx, "t1", userID, "usdt_trc20", "USDT", 10000000, "chain-deposit-1")
	if err != nil || orderID == "" || boundAddress != address {
		t.Fatalf("create chain order = %q, %q, %v; want order and %q", orderID, boundAddress, err, address)
	}

	var boundOrder string
	var status int16
	if err := env.depositPool.QueryRow(env.ctx, `SELECT order_id, status FROM deposit_addresses WHERE address=$1`, address).
		Scan(&boundOrder, &status); err != nil {
		t.Fatalf("read bound address: %v", err)
	}
	if boundOrder != orderID || status != 2 {
		t.Fatalf("address bound to %q status=%d, want %q/2", boundOrder, status, orderID)
	}

	replayID, replayAddress, err := env.server.deposit.CreateChainDepositOrder(env.ctx, "t1", userID, "usdt_trc20", "USDT", 10000000, "chain-deposit-1")
	if err != nil || replayID != orderID || replayAddress != address {
		t.Fatalf("replay = %q, %q, %v; want %q, %q", replayID, replayAddress, err, orderID, address)
	}
	var orders, bound int
	if err := env.depositPool.QueryRow(env.ctx, `SELECT count(*) FROM deposit_orders`).Scan(&orders); err != nil {
		t.Fatalf("count orders: %v", err)
	}
	if err := env.depositPool.QueryRow(env.ctx, `SELECT count(*) FROM deposit_addresses WHERE order_id IS NOT NULL`).Scan(&bound); err != nil {
		t.Fatalf("count bound addresses: %v", err)
	}
	if orders != 1 || bound != 1 {
		t.Fatalf("orders=%d bound=%d, want 1/1 after replay", orders, bound)
	}
}

// TestCreateFiatDepositResponseUnchanged pins the fiat contract: no chain fields
// and no address binding, so existing clients keep their exact response.
func TestCreateFiatDepositResponseUnchanged(t *testing.T) {
	env := newTestEnv(t, testConfig())
	env.seedChainChannel(t)
	env.importCollectionAddress(t, strings.Repeat("22", 20))
	token, _ := env.registerAndLogin(t, "fiatplayer", "password-123")

	rec := env.request(t, http.MethodPost, "/v1/deposits",
		map[string]any{"channel_id": "bank_cn_01", "currency": "CNY", "amount_minor": 1000},
		token, map[string]string{"Idempotency-Key": "fiat-deposit-1"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("fiat deposit status = %d, body=%s", rec.Code, rec.Body.String())
	}
	data := decodeData(t, rec)
	for _, key := range []string{"pay_address", "chain", "pay_amount_minor"} {
		if _, present := data[key]; present {
			t.Fatalf("fiat response carries chain field %q: %s", key, rec.Body.String())
		}
	}
	if data["order_id"] == "" || data["status"] != "PENDING" || data["amount_minor"] != float64(1000) || data["currency"] != "CNY" {
		t.Fatalf("fiat response = %v", data)
	}
	var bound int
	if err := env.depositPool.QueryRow(env.ctx, `SELECT count(*) FROM deposit_addresses WHERE order_id IS NOT NULL`).Scan(&bound); err != nil {
		t.Fatalf("count bound addresses: %v", err)
	}
	if bound != 0 {
		t.Fatalf("fiat deposit bound %d collection addresses, want 0", bound)
	}
}

func TestGatewayDepositStorePoolExhaustionLeavesNoOrder(t *testing.T) {
	env := newTestEnv(t, testConfig())
	env.seedChainChannel(t)
	_, userID := env.registerAndLogin(t, "chainempty", "password-123")

	if _, _, err := env.server.deposit.CreateChainDepositOrder(env.ctx, "t1", userID, "usdt_trc20", "USDT", 10000000, "chain-empty-1"); !errors.Is(err, deposit.ErrNoAddress) {
		t.Fatalf("empty pool error = %v, want ErrNoAddress", err)
	}
	var count int
	if err := env.depositPool.QueryRow(env.ctx, `SELECT count(*) FROM deposit_orders WHERE idempotency_key='chain-empty-1'`).Scan(&count); err != nil {
		t.Fatalf("count orders: %v", err)
	}
	if count != 0 {
		t.Fatalf("orders = %d, want 0 after the failed address allocation", count)
	}
}

// The wired store still enforces responsible gambling independently of the
// public issuance gate.
func TestGatewayDepositStoreRespectsSelfExclusion(t *testing.T) {
	env := newTestEnvWithResponsible(t, responsible.Config{})
	env.seedChainChannel(t)
	address := env.importCollectionAddress(t, strings.Repeat("33", 20))
	token, userID := env.registerAndLogin(t, "chainexcluded", "password-123")

	rec := env.requestRaw(t, http.MethodPost, "/v1/rg/self-exclusion", `{"duration":"permanent","confirm":true}`, token, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("self-exclusion status = %d, body=%s", rec.Code, rec.Body.String())
	}

	var violation *responsible.Violation
	if _, _, err := env.server.deposit.CreateChainDepositOrder(env.ctx, "t1", userID, "usdt_trc20", "USDT", 10000000, "chain-excluded-1"); !errors.As(err, &violation) || violation.Code != "RG_SELF_EXCLUDED" {
		t.Fatalf("excluded chain deposit error = %v, want RG_SELF_EXCLUDED", err)
	}
	var orders, bound int
	if err := env.depositPool.QueryRow(env.ctx, `SELECT count(*) FROM deposit_orders`).Scan(&orders); err != nil {
		t.Fatalf("count orders: %v", err)
	}
	if err := env.depositPool.QueryRow(env.ctx, `SELECT count(*) FROM deposit_addresses WHERE order_id IS NOT NULL`).Scan(&bound); err != nil {
		t.Fatalf("count bound addresses: %v", err)
	}
	if orders != 0 || bound != 0 {
		t.Fatalf("blocked deposit left orders=%d bound=%d, want 0/0", orders, bound)
	}
	var status int16
	if err := env.depositPool.QueryRow(env.ctx, `SELECT status FROM deposit_addresses WHERE address=$1`, address).Scan(&status); err != nil {
		t.Fatalf("read address: %v", err)
	}
	if status != 1 {
		t.Fatalf("address status = %d, want 1 (still free after a blocked deposit)", status)
	}
}
