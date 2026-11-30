package main

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"bcgame/internal/deposit"
)

// seedWiringChainChannel adds the chain tables and the operator-configured USDT
// collection channel to the composed gateway's deposit schema.
func seedWiringChainChannel(t *testing.T, env wiringStack) string {
	t.Helper()
	pool := env.pools["deposit"]
	applyWiringMigration(t, pool, "../../db/deposit/migrations/007_usdt_chain.sql")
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

// TestGatewayChainDepositWiring drives the exact assembly main ships: a player
// creates an on-chain deposit, receives the bound collection address, and the
// recorded chain fact credits the wallet through the existing sweep/callback
// path — no second crediting route.
func TestGatewayChainDepositWiring(t *testing.T) {
	env := newWiringStack(t)
	ctx := context.Background()
	address := seedWiringChainChannel(t, env)
	token, userID := wiringRegisterAndLogin(t, env, "chain_wiring_player")

	rec := wiringRequest(env, http.MethodPost, "/v1/deposits",
		`{"channel_id":"usdt_trc20","currency":"USDT","amount_minor":1000000}`, token, "wiring-chain-1")
	if rec.Code != http.StatusCreated {
		t.Fatalf("chain deposit = %d body=%s", rec.Code, rec.Body.String())
	}
	var created struct {
		OrderID        string `json:"order_id"`
		Chain          string `json:"chain"`
		PayAddress     string `json:"pay_address"`
		PayAmountMinor int64  `json:"pay_amount_minor"`
	}
	wiringData(t, rec, &created)
	if created.OrderID == "" || created.PayAddress != address || created.Chain != deposit.ChainTRC20 || created.PayAmountMinor != 1000000 {
		t.Fatalf("chain deposit response = %+v, want order/bound address %q/trc20/1000000", created, address)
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
	token, _ := wiringRegisterAndLogin(t, env, "chain_excluded_p")

	rec := wiringRequest(env, http.MethodPost, "/v1/rg/self-exclusion", `{"duration":"permanent","confirm":true}`, token, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("self-exclusion = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = wiringRequest(env, http.MethodPost, "/v1/deposits",
		`{"channel_id":"usdt_trc20","currency":"USDT","amount_minor":1000000}`, token, "wiring-chain-excluded")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "RG_SELF_EXCLUDED") {
		t.Fatalf("excluded chain deposit = %d body=%s, want 403 RG_SELF_EXCLUDED", rec.Code, rec.Body.String())
	}
	var orders int
	if err := env.pools["deposit"].QueryRow(context.Background(), `SELECT count(*) FROM deposit_orders`).Scan(&orders); err != nil {
		t.Fatalf("count orders: %v", err)
	}
	if orders != 0 {
		t.Fatalf("blocked chain deposit created %d orders, want 0", orders)
	}
}
