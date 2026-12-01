package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"bcgame/internal/deposit"
	"bcgame/internal/responsible"
)

// seedWiringChainChannel adds the chain tables and the operator-configured USDT
// collection channel to the composed gateway's deposit schema.
func seedWiringChainChannel(t *testing.T, env wiringStack) string {
	t.Helper()
	pool := env.pools["deposit"]
	applyWiringMigration(t, pool, "../../db/deposit/migrations/007_usdt_chain.sql")
	applyWiringMigration(t, pool, "../../db/deposit/migrations/008_trc20_receipts.sql")
	applyWiringMigration(t, pool, "../../db/deposit/migrations/010_chain_readiness.sql")
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
		VALUES ('usdt_trc20', 't1', 'usdt_trc20', 'crypto', 'USDT', 1, 1000000000)`); err != nil {
		t.Fatalf("seed crypto channel: %v", err)
	}
	address, err := deposit.TronHexToBase58("41" + strings.Repeat("11", 20))
	if err != nil {
		t.Fatalf("collection address: %v", err)
	}
	if _, err := env.deposit.ImportAddresses(context.Background(), "t1", deposit.ChainTRC20, []string{address}, "wiring-batch-1"); err != nil {
		t.Fatalf("import addresses: %v", err)
	}
	return address
}

// Static registration and a checkpoint are not proof that scanning and
// settlement are running. Exercise the production gateway wiring with both.
func TestGatewayChainDepositWiringRemainsClosed(t *testing.T) {
	t.Setenv("DEPOSIT_CHAIN_CONFIG", `{"custom_collection":{"tenant_id":"t1","chain":"trc20","contract":"41a614f803b6fd780986a42c78ec9c7f77e6ded13c"}}`)
	env := newWiringStack(t)
	seedWiringChainChannel(t, env)
	ctx := context.Background()
	if _, err := env.pools["deposit"].Exec(ctx, `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
		VALUES ('custom_collection', 't1', 'custom_collection', 'crypto', 'USDT', 1, 1000000000);
		INSERT INTO chain_scan_cursors (tenant_id, chain, last_block, last_block_hash)
		VALUES ('t1', 'trc20', 100, 'offline-checkpoint')`); err != nil {
		t.Fatal(err)
	}
	token, _ := wiringRegisterAndLogin(t, env, "chain_closed_player")
	rec := wiringRequest(env, http.MethodPost, "/v1/deposits",
		`{"channel_id":"custom_collection","currency":"USDT","amount_minor":1000000}`, token, "closed-chain")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "CHAIN_COLLECTION_UNAVAILABLE") {
		t.Fatalf("unproven collection route = %d %s", rec.Code, rec.Body.String())
	}
	var orders, bound int
	if err := env.pools["deposit"].QueryRow(ctx, `SELECT (SELECT count(*) FROM deposit_orders),
		(SELECT count(*) FROM deposit_addresses WHERE order_id IS NOT NULL)`).Scan(&orders, &bound); err != nil || orders != 0 || bound != 0 {
		t.Fatalf("orders = %d, bound = %d, err = %v; want 0/0", orders, bound, err)
	}
}

// TestGatewayChainSettlementWiring covers settlement of an already issued
// order independently of the public first-issuance gate.
func TestGatewayChainSettlementWiring(t *testing.T) {
	env := newWiringStack(t)
	ctx := context.Background()
	address := seedWiringChainChannel(t, env)
	_, userID := wiringRegisterAndLogin(t, env, "chain_wiring_player")

	orderID, bound, _, err := env.deposit.CreateChainDepositOrder(ctx, "t1", userID, "usdt_trc20", "USDT", 1000000, "wiring-chain-1")
	if err != nil || orderID == "" || bound != address {
		t.Fatalf("seed bound order = %q, %q, %v; want order and %q", orderID, bound, err, address)
	}

	depositPool := env.pools["deposit"]
	if _, err := depositPool.Exec(ctx, `
		INSERT INTO chain_transfers
			(tenant_id, chain, address, txid, log_index, block_number, block_hash, contract, amount_minor, currency, confirmed, confirmed_at)
		VALUES ('t1', $1, $2, 'wiring-tx-1', 0, 101, 'hash-101', $3, 1000000, 'USDT', true, now())`,
		deposit.ChainTRC20, address, "41a614f803b6fd780986a42c78ec9c7f77e6ded13c"); err != nil {
		t.Fatalf("seed chain transfer: %v", err)
	}
	adapters := map[string]deposit.Adapter{"usdt_trc20": deposit.NewTRC20Adapter(depositPool, deposit.ChainTRC20)}
	stats, err := env.deposit.SweepOpenDeposits(ctx, env.ledger, adapters, 10)
	if err != nil {
		t.Fatalf("sweep: %v (stats %+v)", err, stats)
	}
	if stats.Paid != 1 {
		t.Fatalf("sweep stats = %+v, want 1 paid", stats)
	}
	var available int64
	if err := env.pools["ledger"].QueryRow(ctx, `
		SELECT b.available_minor FROM account_balances b
		JOIN ledger_accounts a ON a.id = b.account_id
		WHERE a.tenant_id='t1' AND a.user_id=$1 AND a.currency='USDT'`, userID).Scan(&available); err != nil {
		t.Fatalf("query USDT wallet: %v", err)
	}
	if available != 1000000 {
		t.Fatalf("USDT wallet available = %d, want 1000000", available)
	}
}

// TestGatewayChainDepositPolicyWiring proves buildGateway injects the
// responsible-gambling policy into the store the on-chain path uses: a
// self-excluded player cannot open a collection order.
func TestGatewayChainDepositPolicyWiring(t *testing.T) {
	env := newWiringStack(t)
	seedWiringChainChannel(t, env)
	token, userID := wiringRegisterAndLogin(t, env, "chain_excluded_p")

	rec := wiringRequest(env, http.MethodPost, "/v1/rg/self-exclusion", `{"duration":"permanent","confirm":true}`, token, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("self-exclusion = %d body=%s", rec.Code, rec.Body.String())
	}
	var violation *responsible.Violation
	if _, _, _, err := env.deposit.CreateChainDepositOrder(context.Background(), "t1", userID, "usdt_trc20", "USDT", 1000000, "wiring-chain-excluded"); !errors.As(err, &violation) || violation.Code != "RG_SELF_EXCLUDED" {
		t.Fatalf("excluded chain deposit error = %v, want RG_SELF_EXCLUDED", err)
	}
	var orders int
	if err := env.pools["deposit"].QueryRow(context.Background(), `SELECT count(*) FROM deposit_orders`).Scan(&orders); err != nil {
		t.Fatalf("count orders: %v", err)
	}
	if orders != 0 {
		t.Fatalf("blocked chain deposit created %d orders, want 0", orders)
	}
}

// TestGatewayChainDepositWiringIssuesWhenReady drives the production assembly
// end to end: with a registration, a verified cursor and both fresh heartbeats
// the gateway issues the collection order with its bound address.
func TestGatewayChainDepositWiringIssuesWhenReady(t *testing.T) {
	t.Setenv("DEPOSIT_CHAIN_CONFIG", `{"custom_collection":{"tenant_id":"t1","chain":"trc20","contract":"41a614f803b6fd780986a42c78ec9c7f77e6ded13c"}}`)
	env := newWiringStack(t)
	address := seedWiringChainChannel(t, env)
	ctx := context.Background()
	if _, err := env.pools["deposit"].Exec(ctx, `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
		VALUES ('custom_collection', 't1', 'custom_collection', 'crypto', 'USDT', 1, 1000000000);
		INSERT INTO chain_scan_cursors (tenant_id, chain, last_block, last_block_hash)
		VALUES ('t1', 'trc20', 100, '0xcheckpoint')`); err != nil {
		t.Fatal(err)
	}
	for _, service := range []string{deposit.HeartbeatScan, deposit.HeartbeatSweep} {
		if err := env.deposit.RecordChainHeartbeat(ctx, "t1", service, time.Now().UTC(), "wiring"); err != nil {
			t.Fatalf("record %s heartbeat: %v", service, err)
		}
	}
	token, _ := wiringRegisterAndLogin(t, env, "chain_open_player")
	rec := wiringRequest(env, http.MethodPost, "/v1/deposits",
		`{"channel_id":"custom_collection","currency":"USDT","amount_minor":1000000}`, token, "open-chain")
	if rec.Code != http.StatusCreated {
		t.Fatalf("ready collection route = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), address) || !strings.Contains(rec.Body.String(), `"pay_amount_minor":1000000`) {
		t.Fatalf("chain issuance response is missing the binding: %s", rec.Body.String())
	}
	if rec := wiringRequest(env, http.MethodGet, "/v1/payment/channels?currency=USDT", "", token, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "custom_collection") {
		t.Fatalf("ready collection channel hidden: %d %s", rec.Code, rec.Body.String())
	}
}
