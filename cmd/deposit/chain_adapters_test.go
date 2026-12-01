package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"bcgame/internal/deposit"
	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5/pgxpool"
)

// testUSDTContractHex is the mainnet USDT contract in TRON hex form. It is a
// configuration value in production; the test only needs a well-formed one.
const testUSDTContractHex = "41a614f803b6fd780986a42c78ec9c7f77e6ded13c"
const testDepositChainConfig = `{"usdt_trc20":{"tenant_id":"t1","chain":"trc20","contract":"` + testUSDTContractHex + `"}}`

func TestLoadDepositAdaptersRegistersTRC20Adapter(t *testing.T) {
	t.Setenv("DEPOSIT_CHANNELS", " sandbox, usdt_trc20 ")
	t.Setenv("DEPOSIT_CHANNEL_CONFIG", "")
	t.Setenv("DEPOSIT_CHAIN_CONFIG", testDepositChainConfig)

	adapters, err := loadDepositAdapters(nil)
	if err != nil {
		t.Fatalf("load adapters: %v", err)
	}
	if len(adapters) != 2 {
		t.Fatalf("adapter count = %d, want 2", len(adapters))
	}
	if _, ok := adapters["usdt_trc20"].(*deposit.TRC20Adapter); !ok {
		t.Fatalf("chain adapter type = %T, want *deposit.TRC20Adapter", adapters["usdt_trc20"])
	}
	if _, ok := adapters["sandbox"].(*deposit.SandboxAdapter); !ok {
		t.Fatalf("sandbox adapter type = %T, want *deposit.SandboxAdapter", adapters["sandbox"])
	}
}

func TestLoadDepositAdaptersAcceptsExplicitTRC20Chain(t *testing.T) {
	t.Setenv("DEPOSIT_CHANNELS", "usdt_trc20")
	t.Setenv("DEPOSIT_CHANNEL_CONFIG", "")
	t.Setenv("DEPOSIT_CHAIN_CONFIG", strings.Replace(testDepositChainConfig, testUSDTContractHex, strings.ToUpper(testUSDTContractHex), 1))

	adapters, err := loadDepositAdapters(nil)
	if err != nil {
		t.Fatalf("load adapters: %v", err)
	}
	if _, ok := adapters["usdt_trc20"].(*deposit.TRC20Adapter); !ok {
		t.Fatalf("chain adapter type = %T, want *deposit.TRC20Adapter", adapters["usdt_trc20"])
	}
}

func TestLoadDepositAdaptersKeepsFiatChannelsOnHTTP(t *testing.T) {
	t.Setenv("DEPOSIT_CHANNELS", "sandbox,bank_cn_01,usdt_trc20")
	t.Setenv("DEPOSIT_CHANNEL_CONFIG", `{"bank_cn_01":{"base_url":"http://127.0.0.1:9/channel","token":"secret","timeout":"1s"}}`)
	t.Setenv("DEPOSIT_CHAIN_CONFIG", testDepositChainConfig)

	adapters, err := loadDepositAdapters(nil)
	if err != nil {
		t.Fatalf("load adapters: %v", err)
	}
	if _, ok := adapters["bank_cn_01"].(*deposit.HTTPAdapter); !ok {
		t.Fatalf("fiat adapter type = %T, want *deposit.HTTPAdapter", adapters["bank_cn_01"])
	}
	if _, ok := adapters["usdt_trc20"].(*deposit.TRC20Adapter); !ok {
		t.Fatalf("chain adapter type = %T, want *deposit.TRC20Adapter", adapters["usdt_trc20"])
	}
}

func TestLoadDepositAdaptersRejectsBadChainConfiguration(t *testing.T) {
	tests := []struct {
		name       string
		channels   string
		httpConfig string
		chainJSON  string
		wantErr    string
	}{
		{name: "malformed JSON", channels: "usdt_trc20", chainJSON: `{`, wantErr: "DEPOSIT_CHAIN_CONFIG JSON"},
		{name: "trailing JSON", channels: "usdt_trc20", chainJSON: `{} {}`, wantErr: "DEPOSIT_CHAIN_CONFIG JSON"},
		{name: "null config", channels: "usdt_trc20", chainJSON: `null`, wantErr: "must be an object"},
		{name: "unknown field", channels: "usdt_trc20", chainJSON: `{"usdt_trc20":{"contract":"` + testUSDTContractHex + `","typo":1}}`, wantErr: "unknown field"},
		{name: "missing tenant", channels: "usdt_trc20", chainJSON: `{"usdt_trc20":{"chain":"trc20","contract":"` + testUSDTContractHex + `"}}`, wantErr: "tenant_id"},
		{name: "missing chain", channels: "usdt_trc20", chainJSON: `{"usdt_trc20":{"tenant_id":"t1","contract":"` + testUSDTContractHex + `"}}`, wantErr: "chain"},
		{name: "duplicate channel", channels: "usdt_trc20", chainJSON: `{"usdt_trc20":{"tenant_id":"t1","chain":"trc20","contract":"` + testUSDTContractHex + `"},"usdt_trc20":{"tenant_id":"t1","chain":"trc20","contract":"` + testUSDTContractHex + `"}}`, wantErr: "duplicate"},
		{name: "missing contract", channels: "usdt_trc20", chainJSON: `{"usdt_trc20":{}}`, wantErr: "contract"},
		{name: "blank contract", channels: "usdt_trc20", chainJSON: `{"usdt_trc20":{"contract":"   "}}`, wantErr: "contract"},
		{name: "base58 contract", channels: "usdt_trc20", chainJSON: `{"usdt_trc20":{"contract":"TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t"}}`, wantErr: "contract"},
		{name: "short contract", channels: "usdt_trc20", chainJSON: `{"usdt_trc20":{"contract":"41a614"}}`, wantErr: "contract"},
		{name: "non hex contract", channels: "usdt_trc20", chainJSON: `{"usdt_trc20":{"contract":"41zz14f803b6fd780986a42c78ec9c7f77e6ded13c"}}`, wantErr: "contract"},
		{name: "unsupported chain", channels: "usdt_trc20", chainJSON: strings.Replace(testDepositChainConfig, `"chain":"trc20"`, `"chain":"erc20"`, 1), wantErr: "chain"},
		{name: "configured channel not selected", channels: "sandbox", chainJSON: testDepositChainConfig, wantErr: "not selected"},
		{name: "empty channel config id", channels: "usdt_trc20", chainJSON: `{" usdt_trc20 ":{"contract":"` + testUSDTContractHex + `"}}`, wantErr: "channel id"},
		{
			name: "channel in both adapter maps", channels: "usdt_trc20",
			httpConfig: `{"usdt_trc20":{"base_url":"http://127.0.0.1:9/channel","token":"secret","timeout":"1s"}}`,
			chainJSON:  testDepositChainConfig,
			wantErr:    "both",
		},
		{
			name: "selected chain channel missing config", channels: "sandbox,usdt_trc20",
			chainJSON: `{}`, wantErr: "no adapter configuration",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("DEPOSIT_CHANNELS", tt.channels)
			t.Setenv("DEPOSIT_CHANNEL_CONFIG", tt.httpConfig)
			t.Setenv("DEPOSIT_CHAIN_CONFIG", tt.chainJSON)
			adapters, err := loadDepositAdapters(nil)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("load adapters = %v, %v; want error containing %q", adapters, err, tt.wantErr)
			}
		})
	}
}

func chainAdapterTestPool(t *testing.T, kind string) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("chain_adapter_%s_%d", kind, os.Getpid())
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	ctx := context.Background()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Errorf("cleanup chain adapter schema: %v", err)
		}
	})
	return pool
}

// TestTRC20SweepCreditsThroughProcessCallback drives the shipped registry: the
// channel is selected by env, the adapter is registered by loadDepositAdapters,
// and the internal sweep credits the order through the existing callback path.
func TestTRC20SweepCreditsThroughProcessCallback(t *testing.T) {
	t.Setenv("DEPOSIT_CHANNELS", "usdt_trc20")
	t.Setenv("DEPOSIT_CHANNEL_CONFIG", "")
	t.Setenv("DEPOSIT_CHAIN_CONFIG", testDepositChainConfig)

	ctx := context.Background()
	pool := chainAdapterTestPool(t, "deposit")
	for _, name := range []string{"001_init.sql", "002_diffs.sql", "007_usdt_chain.sql", "008_trc20_receipts.sql", "010_chain_readiness.sql"} {
		runMigration(t, pool, "../../db/deposit/migrations/"+name)
	}
	ledgerPool := chainAdapterTestPool(t, "ledger")
	runMigration(t, ledgerPool, "../../db/ledger/migrations/001_init.sql")
	if _, err := ledgerPool.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1','test','CNY')`); err != nil {
		t.Fatal(err)
	}
	adapters, err := loadDepositAdapters(pool)
	if err != nil {
		t.Fatalf("load adapters: %v", err)
	}
	store := deposit.NewStore(pool)
	h := newHandler(store, ledger.NewStore(ledgerPool), nil, adapters, cmdAdminToken, nil, nil)
	if _, err := pool.Exec(ctx, `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
		VALUES ('usdt_trc20', 't1', 'usdt_trc20', 'crypto', 'USDT', 1, 1000000000)`); err != nil {
		t.Fatalf("seed crypto channel: %v", err)
	}
	address, err := deposit.TronHexToBase58("41" + strings.Repeat("11", 20))
	if err != nil {
		t.Fatalf("collection address: %v", err)
	}
	if _, err := store.ImportAddresses(ctx, "t1", deposit.ChainTRC20, []string{address}, "batch-1"); err != nil {
		t.Fatalf("import addresses: %v", err)
	}
	orderID, bound, _, err := store.CreateChainDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 1000000, "chain-sweep-1")
	if err != nil {
		t.Fatalf("create chain order: %v", err)
	}
	if bound != address {
		t.Fatalf("bound address = %q, want %q", bound, address)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO chain_transfers
			(tenant_id, chain, address, txid, log_index, block_number, block_hash, contract, amount_minor, currency, confirmed, confirmed_at)
		VALUES ('t1', $1, $2, 'tx-sweep-1', 0, 101, 'hash-101', $3, 1000000, 'USDT', true, now())`,
		deposit.ChainTRC20, address, testUSDTContractHex); err != nil {
		t.Fatalf("seed chain transfer: %v", err)
	}

	rec := postBody(t, h, "/internal/sweep-deposits", `{"limit":10}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("sweep status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var stats deposit.SweepStats
	if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil {
		t.Fatalf("decode sweep stats: %v", err)
	}
	if stats.Paid != 1 || stats.Errors != 0 {
		t.Fatalf("sweep stats = %+v, want paid=1 errors=0", stats)
	}
	var status int16
	var credited int64
	var channelOrderID string
	if err := pool.QueryRow(ctx, `SELECT status, credited_minor, channel_order_id FROM deposit_orders WHERE id=$1`, orderID).
		Scan(&status, &credited, &channelOrderID); err != nil {
		t.Fatalf("read order: %v", err)
	}
	if status != 4 || credited != 1000000 || channelOrderID != "trc20:"+orderID {
		t.Fatalf("order status=%d credited=%d channel_order_id=%q, want 4/1000000/trc20:%s", status, credited, channelOrderID, orderID)
	}
	var available int64
	if err := ledgerPool.QueryRow(ctx, `
		SELECT b.available_minor FROM account_balances b
		JOIN ledger_accounts a ON a.id = b.account_id
		WHERE a.tenant_id='t1' AND a.user_id='u1' AND a.currency='USDT'`).Scan(&available); err != nil {
		t.Fatalf("query USDT wallet: %v", err)
	}
	if available != 1000000 {
		t.Fatalf("USDT wallet available = %d, want 1000000", available)
	}

	// A replayed sweep must not credit twice: the callback key belongs to the order.
	rec = postBody(t, h, "/internal/sweep-deposits", `{"limit":10}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("second sweep status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if err := ledgerPool.QueryRow(ctx, `
		SELECT b.available_minor FROM account_balances b
		JOIN ledger_accounts a ON a.id = b.account_id
		WHERE a.tenant_id='t1' AND a.user_id='u1' AND a.currency='USDT'`).Scan(&available); err != nil {
		t.Fatalf("query USDT wallet after replay: %v", err)
	}
	if available != 1000000 {
		t.Fatalf("USDT wallet after replay = %d, want unchanged 1000000", available)
	}
}
