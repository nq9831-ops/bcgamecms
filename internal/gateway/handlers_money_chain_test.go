package gateway

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"bcgame/internal/deposit"
	"bcgame/internal/responsible"
)

// seedChainChannel adds the chain tables and the USDT collection channel to the
// gateway's deposit schema. The channel row is operator configuration, exactly
// as in production.
func (e *testEnv) seedChainChannel(t *testing.T) {
	t.Helper()
	applyMigrations(t, e.ctx, e.depositPool,
		"../../db/deposit/migrations/007_usdt_chain.sql",
		"../../db/deposit/migrations/008_trc20_receipts.sql",
		"../../db/deposit/migrations/010_chain_readiness.sql")
	if _, err := e.depositPool.Exec(e.ctx, `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
		VALUES ('usdt_trc20', 't1', 'usdt_trc20', 'crypto', 'USDT', 1, 1000000000)`); err != nil {
		t.Fatalf("seed crypto channel: %v", err)
	}
}

const chainTestContract = "41a614f803b6fd780986a42c78ec9c7f77e6ded13c"

// registerChainChannel installs the production registration map the gateway
// consults before any chain issuance branch. Without it a collection channel
// stays closed even when the readiness signals are green.
func (e *testEnv) registerChainChannel(t *testing.T) {
	t.Helper()
	e.server.chainRegistrations = map[string]deposit.ChainRegistration{
		"usdt_trc20": {TenantID: "t1", Chain: deposit.ChainTRC20, Contract: chainTestContract},
	}
}

func (e *testEnv) seedChainCursor(t *testing.T) {
	t.Helper()
	if _, err := e.depositPool.Exec(e.ctx, `
		INSERT INTO chain_scan_cursors (tenant_id, chain, last_block, last_block_hash)
		VALUES ('t1', 'trc20', 100, '0xabcd')
		ON CONFLICT (tenant_id, chain) DO UPDATE SET last_block_hash = '0xabcd'`); err != nil {
		t.Fatalf("seed cursor: %v", err)
	}
}

func (e *testEnv) writeChainHeartbeat(t *testing.T, service string, age time.Duration) {
	t.Helper()
	if err := e.server.deposit.RecordChainHeartbeat(e.ctx, "t1", service,
		time.Now().UTC().Add(-age), "test"); err != nil {
		t.Fatalf("seed %s heartbeat: %v", service, err)
	}
}

// markChainReady installs every signal ChainReady checks: cursor plus both
// fresh heartbeats.
func (e *testEnv) markChainReady(t *testing.T) {
	t.Helper()
	e.seedChainCursor(t)
	e.writeChainHeartbeat(t, deposit.HeartbeatScan, 0)
	e.writeChainHeartbeat(t, deposit.HeartbeatSweep, 0)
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

// TestCreateChainDepositRequiresReadiness pins the gate: without fresh scan and
// sweep heartbeats over a verified cursor, a registered collection channel stays
// 503 CHAIN_COLLECTION_UNAVAILABLE and hidden; once both signals and the cursor
// exist, issuance returns the bound address. An unregistered (legacy-name)
// collection channel stays closed even when the signals are green.
func TestCreateChainDepositRequiresReadiness(t *testing.T) {
	env := newTestEnv(t, testConfig())
	env.seedChainChannel(t)
	address := env.importCollectionAddress(t, strings.Repeat("66", 20))
	env.registerChainChannel(t)
	token, _ := env.registerAndLogin(t, "chainnotready", "password-123")
	rec := env.request(t, http.MethodPost, "/v1/deposits",
		map[string]any{"channel_id": "usdt_trc20", "currency": "USDT", "amount_minor": 1000000},
		token, map[string]string{"Idempotency-Key": "chain-not-ready"})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unready collection status = %d: %s", rec.Code, rec.Body.String())
	}
	if code, _, _ := decodeError(t, rec); code != "CHAIN_COLLECTION_UNAVAILABLE" {
		t.Fatalf("error code = %q, want CHAIN_COLLECTION_UNAVAILABLE", code)
	}
	if rec := env.request(t, http.MethodGet, "/v1/payment/channels?currency=USDT", nil, token, nil); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "usdt_trc20") {
		t.Fatalf("unavailable self-collection is still advertised: %d %s", rec.Code, rec.Body.String())
	}
	var count int
	if err := env.depositPool.QueryRow(env.ctx, `SELECT count(*) FROM deposit_orders`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("orders = %d, err = %v; want 0", count, err)
	}

	env.markChainReady(t)
	rec = env.request(t, http.MethodPost, "/v1/deposits",
		map[string]any{"channel_id": "usdt_trc20", "currency": "USDT", "amount_minor": 1000000},
		token, map[string]string{"Idempotency-Key": "chain-ready"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("ready collection status = %d: %s", rec.Code, rec.Body.String())
	}
	data := decodeData(t, rec)
	if data["order_id"] == "" || data["status"] != "PENDING" || data["amount_minor"] != float64(1000000) ||
		data["currency"] != "USDT" || data["chain"] != "trc20" || data["pay_address"] != address ||
		data["pay_amount_minor"] != float64(1000000) {
		t.Fatalf("chain deposit response = %v", data)
	}
	var bound string
	if err := env.depositPool.QueryRow(env.ctx, `SELECT order_id FROM deposit_addresses WHERE address=$1`, address).Scan(&bound); err != nil {
		t.Fatalf("read binding: %v", err)
	}
	if bound != data["order_id"] {
		t.Fatalf("bound order = %q, want %q", bound, data["order_id"])
	}
	if rec := env.request(t, http.MethodGet, "/v1/payment/channels?currency=USDT", nil, token, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "usdt_trc20") {
		t.Fatalf("ready self-collection is not advertised: %d %s", rec.Code, rec.Body.String())
	}
}

func TestCreateChainDepositBlocksOnEachMissingSignal(t *testing.T) {
	for _, tc := range []struct {
		name  string
		slug  string
		setup func(*testEnv)
	}{
		{"cursor missing", "cursormiss", func(e *testEnv) {
			e.writeChainHeartbeat(t, deposit.HeartbeatScan, 0)
			e.writeChainHeartbeat(t, deposit.HeartbeatSweep, 0)
		}},
		{"scan heartbeat missing", "scanmiss", func(e *testEnv) {
			e.seedChainCursor(t)
			e.writeChainHeartbeat(t, deposit.HeartbeatSweep, 0)
		}},
		{"scan heartbeat expired", "scanstale", func(e *testEnv) {
			e.seedChainCursor(t)
			e.writeChainHeartbeat(t, deposit.HeartbeatScan, 15*time.Minute)
			e.writeChainHeartbeat(t, deposit.HeartbeatSweep, 0)
		}},
		{"sweep heartbeat expired", "sweepstale", func(e *testEnv) {
			e.seedChainCursor(t)
			e.writeChainHeartbeat(t, deposit.HeartbeatScan, 0)
			e.writeChainHeartbeat(t, deposit.HeartbeatSweep, 25*time.Minute)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t, testConfig())
			env.seedChainChannel(t)
			env.importCollectionAddress(t, strings.Repeat("67", 20))
			env.registerChainChannel(t)
			tc.setup(env)
			token, _ := env.registerAndLogin(t, "chain"+tc.slug, "password-123")
			rec := env.request(t, http.MethodPost, "/v1/deposits",
				map[string]any{"channel_id": "usdt_trc20", "currency": "USDT", "amount_minor": 1000000},
				token, map[string]string{"Idempotency-Key": "gate-" + tc.slug})
			if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "CHAIN_COLLECTION_UNAVAILABLE") {
				t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
			}
			if rec := env.request(t, http.MethodGet, "/v1/payment/channels?currency=USDT", nil, token, nil); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "usdt_trc20") {
				t.Fatalf("unready channel advertised: %d %s", rec.Code, rec.Body.String())
			}
			var orders int
			if err := env.depositPool.QueryRow(env.ctx, `SELECT count(*) FROM deposit_orders`).Scan(&orders); err != nil || orders != 0 {
				t.Fatalf("orders = %d err = %v; want 0", orders, err)
			}
		})
	}
}

// A legacy-named crypto channel without a registration never issues, even with
// green signals: registration is what maps a channel to the chain stack.
func TestUnregisteredLegacyCollectionStaysClosed(t *testing.T) {
	env := newTestEnv(t, testConfig())
	env.seedChainChannel(t)
	env.importCollectionAddress(t, strings.Repeat("68", 20))
	env.markChainReady(t)
	token, _ := env.registerAndLogin(t, "chainlegacy", "password-123")
	rec := env.request(t, http.MethodPost, "/v1/deposits",
		map[string]any{"channel_id": "usdt_trc20", "currency": "USDT", "amount_minor": 1000000},
		token, map[string]string{"Idempotency-Key": "legacy-closed"})
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "CHAIN_COLLECTION_UNAVAILABLE") {
		t.Fatalf("legacy unregistered status = %d: %s", rec.Code, rec.Body.String())
	}
}

// Readiness is a database read: an outage must fail closed to 503, not 500, and
// must keep hiding the channel.
func TestChainReadinessDBFailureFailsClosed(t *testing.T) {
	env := newTestEnv(t, testConfig())
	env.seedChainChannel(t)
	env.importCollectionAddress(t, strings.Repeat("69", 20))
	env.registerChainChannel(t)
	env.markChainReady(t)
	token, _ := env.registerAndLogin(t, "chaindbfail", "password-123")
	if rec := env.request(t, http.MethodGet, "/v1/payment/channels?currency=USDT", nil, token, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "usdt_trc20") {
		t.Fatalf("ready channel missing: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := env.depositPool.Exec(env.ctx, `DROP TABLE chain_service_heartbeats`); err != nil {
		t.Fatal(err)
	}
	rec := env.request(t, http.MethodPost, "/v1/deposits",
		map[string]any{"channel_id": "usdt_trc20", "currency": "USDT", "amount_minor": 1000000},
		token, map[string]string{"Idempotency-Key": "db-fail"})
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "CHAIN_COLLECTION_UNAVAILABLE") {
		t.Fatalf("readiness outage status = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := env.request(t, http.MethodGet, "/v1/payment/channels?currency=USDT", nil, token, nil); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "usdt_trc20") {
		t.Fatalf("channel advertised during outage: %d %s", rec.Code, rec.Body.String())
	}
	var orders, bound int
	if err := env.depositPool.QueryRow(env.ctx, `SELECT (SELECT count(*) FROM deposit_orders WHERE channel_id='usdt_trc20'),
		(SELECT count(*) FROM deposit_addresses WHERE order_id IS NOT NULL)`).Scan(&orders, &bound); err != nil || orders != 0 || bound != 0 {
		t.Fatalf("orders=%d bound=%d err=%v; want 0/0", orders, bound, err)
	}
}

func TestGatewayDepositStoreReturnsBoundAddress(t *testing.T) {
	env := newTestEnv(t, testConfig())
	env.seedChainChannel(t)
	address := env.importCollectionAddress(t, strings.Repeat("11", 20))
	env.registerChainChannel(t)
	env.markChainReady(t)
	_, userID := env.registerAndLogin(t, "chainplayer", "password-123")

	orderID, boundAddress, boundStatus, err := env.server.deposit.CreateChainDepositOrder(env.ctx, "t1", userID, "usdt_trc20", "USDT", 10000000, "chain-deposit-1")
	if err != nil || orderID == "" || boundAddress != address || boundStatus != 1 {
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

	replayID, replayAddress, replayStatus, err := env.server.deposit.CreateChainDepositOrder(env.ctx, "t1", userID, "usdt_trc20", "USDT", 10000000, "chain-deposit-1")
	if err != nil || replayID != orderID || replayAddress != address || replayStatus != 1 {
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

	if _, _, _, err := env.server.deposit.CreateChainDepositOrder(env.ctx, "t1", userID, "usdt_trc20", "USDT", 10000000, "chain-empty-1"); !errors.Is(err, deposit.ErrNoAddress) {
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
	env.registerChainChannel(t)
	env.markChainReady(t)
	token, userID := env.registerAndLogin(t, "chainexcluded", "password-123")

	rec := env.requestRaw(t, http.MethodPost, "/v1/rg/self-exclusion", `{"duration":"permanent","confirm":true}`, token, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("self-exclusion status = %d, body=%s", rec.Code, rec.Body.String())
	}
	// The readiness gate is open now; the RG policy must still block issuance
	// through the public route with its own code, not the 503.
	if rec := env.request(t, http.MethodPost, "/v1/deposits",
		map[string]any{"channel_id": "usdt_trc20", "currency": "USDT", "amount_minor": 1000000},
		token, map[string]string{"Idempotency-Key": "chain-excluded-http"}); rec.Code == http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "RG_SELF_EXCLUDED") {
		t.Fatalf("excluded chain deposit route = %d %s, want RG_SELF_EXCLUDED", rec.Code, rec.Body.String())
	}

	var violation *responsible.Violation
	if _, _, _, err := env.server.deposit.CreateChainDepositOrder(env.ctx, "t1", userID, "usdt_trc20", "USDT", 10000000, "chain-excluded-1"); !errors.As(err, &violation) || violation.Code != "RG_SELF_EXCLUDED" {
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

func TestChainReadyConfigDefaults(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.ChainReadyScanMaxAge != 10*time.Minute || cfg.ChainReadySweepMaxAge != 10*time.Minute {
		t.Fatalf("chain ready windows = %v/%v, want 10m/10m", cfg.ChainReadyScanMaxAge, cfg.ChainReadySweepMaxAge)
	}
}

// P3 重放真实状态：同幂等键重放已结算（3/4）的链上订单时，响应必须反映订单真实
// 状态并省略收款字段；新建路径（待支付）行为不变，且链上分支与法币分支一样输出
// status_text。
func TestCreateChainDepositReplayReturnsTrueStatus(t *testing.T) {
	env := newTestEnv(t, testConfig())
	env.seedChainChannel(t)
	address := env.importCollectionAddress(t, strings.Repeat("77", 20))
	env.registerChainChannel(t)
	env.markChainReady(t)
	token, _ := env.registerAndLogin(t, "chainreplay", "password-123")

	body := map[string]any{"channel_id": "usdt_trc20", "currency": "USDT", "amount_minor": 1000000}
	headers := map[string]string{"Idempotency-Key": "chain-replay-status"}
	rec := env.request(t, http.MethodPost, "/v1/deposits", body, token, headers)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d: %s", rec.Code, rec.Body.String())
	}
	data := decodeData(t, rec)
	orderID, _ := data["order_id"].(string)
	if data["status"] != "PENDING" || data["status_text"] != "PENDING" ||
		data["pay_address"] != address || data["chain"] != "trc20" || data["pay_amount_minor"] != float64(1000000) {
		t.Fatalf("fresh chain deposit response = %v, want PENDING with the collection fields", data)
	}

	for _, tc := range []struct {
		code int
		want string
	}{{3, "PAID"}, {4, "SUCCESS"}} {
		if _, err := env.depositPool.Exec(env.ctx,
			`UPDATE deposit_orders SET status = $2 WHERE id = $1`, orderID, tc.code); err != nil {
			t.Fatal(err)
		}
		rec = env.request(t, http.MethodPost, "/v1/deposits", body, token, headers)
		if rec.Code != http.StatusCreated {
			t.Fatalf("replay status=%d code = %d: %s", tc.code, rec.Code, rec.Body.String())
		}
		replay := decodeData(t, rec)
		if replay["order_id"] != orderID || replay["status"] != tc.want || replay["status_text"] != tc.want {
			t.Fatalf("replay of settled order %d = %v, want status %s", tc.code, replay, tc.want)
		}
		for _, key := range []string{"pay_address", "pay_amount_minor", "chain"} {
			if _, present := replay[key]; present {
				t.Fatalf("settled replay still carries %s: %v", key, replay)
			}
		}
	}

	// 待支付中的订单（status 2）重放保留收款字段。
	if _, err := env.depositPool.Exec(env.ctx,
		`UPDATE deposit_orders SET status = 2 WHERE id = $1`, orderID); err != nil {
		t.Fatal(err)
	}
	rec = env.request(t, http.MethodPost, "/v1/deposits", body, token, headers)
	if rec.Code != http.StatusCreated {
		t.Fatalf("paying replay code = %d: %s", rec.Code, rec.Body.String())
	}
	paying := decodeData(t, rec)
	if paying["status"] != "PAYING" || paying["status_text"] != "PAYING" || paying["pay_address"] != address {
		t.Fatalf("paying replay = %v, want PAYING with the collection address", paying)
	}
}
