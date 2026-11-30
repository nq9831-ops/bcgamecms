package gateway

import (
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

func TestCreateChainDepositReturnsBoundAddress(t *testing.T) {
	env := newTestEnv(t, testConfig())
	env.seedChainChannel(t)
	address := env.importCollectionAddress(t, strings.Repeat("11", 20))
	token, _ := env.registerAndLogin(t, "chainplayer", "password-123")

	body := map[string]any{"channel_id": "usdt_trc20", "currency": "USDT", "amount_minor": 10000000}
	rec := env.request(t, http.MethodPost, "/v1/deposits", body, token, map[string]string{"Idempotency-Key": "chain-deposit-1"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("chain deposit status = %d, body=%s", rec.Code, rec.Body.String())
	}
	data := decodeData(t, rec)
	orderID, _ := data["order_id"].(string)
	if orderID == "" {
		t.Fatalf("no order id: %s", rec.Body.String())
	}
	if data["pay_address"] != address {
		t.Fatalf("pay_address = %v, want the bound collection address %q", data["pay_address"], address)
	}
	if data["chain"] != deposit.ChainTRC20 {
		t.Fatalf("chain = %v, want %q", data["chain"], deposit.ChainTRC20)
	}
	if data["pay_amount_minor"] != float64(10000000) {
		t.Fatalf("pay_amount_minor = %v, want 10000000", data["pay_amount_minor"])
	}
	if data["status"] != "PENDING" || data["currency"] != "USDT" {
		t.Fatalf("status/currency = %v/%v, want PENDING/USDT", data["status"], data["currency"])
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

	// Replaying the idempotency key returns the same order and the same address.
	replay := env.request(t, http.MethodPost, "/v1/deposits", body, token, map[string]string{"Idempotency-Key": "chain-deposit-1"})
	if replay.Code != http.StatusCreated {
		t.Fatalf("replay status = %d, body=%s", replay.Code, replay.Body.String())
	}
	replayData := decodeData(t, replay)
	if replayData["order_id"] != orderID || replayData["pay_address"] != address {
		t.Fatalf("replay changed order/address: %v vs %v/%v", replayData, orderID, address)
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

func TestCreateChainDepositPoolExhaustionClosesOrder(t *testing.T) {
	env := newTestEnv(t, testConfig())
	env.seedChainChannel(t)
	token, _ := env.registerAndLogin(t, "chainempty", "password-123")

	rec := env.request(t, http.MethodPost, "/v1/deposits",
		map[string]any{"channel_id": "usdt_trc20", "currency": "USDT", "amount_minor": 10000000},
		token, map[string]string{"Idempotency-Key": "chain-empty-1"})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("empty pool status = %d, body=%s, want 503", rec.Code, rec.Body.String())
	}
	code, _, _ := decodeError(t, rec)
	if code != "COLLECTION_ADDRESS_UNAVAILABLE" {
		t.Fatalf("empty pool code = %q, want COLLECTION_ADDRESS_UNAVAILABLE", code)
	}
	var status int16
	if err := env.depositPool.QueryRow(env.ctx, `SELECT status FROM deposit_orders WHERE idempotency_key='chain-empty-1'`).Scan(&status); err != nil {
		t.Fatalf("read order: %v", err)
	}
	if status != 6 {
		t.Fatalf("order status = %d, want 6 (closed), no address-less zombie left pending", status)
	}
}

// TestCreateChainDepositRespectsSelfExclusion proves the on-chain path runs
// through the same responsible-gambling gate as fiat deposits.
func TestCreateChainDepositRespectsSelfExclusion(t *testing.T) {
	env := newTestEnvWithResponsible(t, responsible.Config{})
	env.seedChainChannel(t)
	address := env.importCollectionAddress(t, strings.Repeat("33", 20))
	token, _ := env.registerAndLogin(t, "chainexcluded", "password-123")

	rec := env.requestRaw(t, http.MethodPost, "/v1/rg/self-exclusion", `{"duration":"permanent","confirm":true}`, token, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("self-exclusion status = %d, body=%s", rec.Code, rec.Body.String())
	}

	rec = env.request(t, http.MethodPost, "/v1/deposits",
		map[string]any{"channel_id": "usdt_trc20", "currency": "USDT", "amount_minor": 10000000},
		token, map[string]string{"Idempotency-Key": "chain-excluded-1"})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "RG_SELF_EXCLUDED") {
		t.Fatalf("excluded chain deposit = %d body=%s, want 403 RG_SELF_EXCLUDED", rec.Code, rec.Body.String())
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
