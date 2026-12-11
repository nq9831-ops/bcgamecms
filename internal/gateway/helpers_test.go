package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"bcgame/internal/agent"
	"bcgame/internal/api"
	"bcgame/internal/auth"
	"bcgame/internal/compliance"
	"bcgame/internal/deposit"
	"bcgame/internal/game"
	"bcgame/internal/gamecatalog"
	"bcgame/internal/history"
	"bcgame/internal/ledger"
	"bcgame/internal/lobby"
	"bcgame/internal/notify"
	"bcgame/internal/promo"
	"bcgame/internal/responsible"
	"bcgame/internal/tablegame"
	"bcgame/internal/vip"
	"bcgame/internal/withdraw"

	"github.com/jackc/pgx/v5/pgxpool"
)

var testBaseDSN = func() string {
	if dsn := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL")); dsn != "" {
		return dsn
	}
	return "postgres://postgres@127.0.0.1:54329/bcgame_test_contract?sslmode=disable"
}()

const testCallbackSecret = "test-callback-secret"

const (
	testSchemaAuth     = "gw_auth"
	testSchemaLedger   = "gw_ledger"
	testSchemaDeposit  = "gw_deposit"
	testSchemaWithdraw = "gw_withdraw"
	testSchemaGame     = "gw_game"
	testSchemaLobby    = "gw_lobby"
	testSchemaPromo    = "gw_promo"
	testSchemaAgent    = "gw_agent"
	testSchemaVIP      = "gw_vip"

	testSchemaResponsible = "gw_responsible"
	testSchemaNotify      = "gw_notify"
)

var testSchemaSequence atomic.Uint64

type testEnv struct {
	ctx          context.Context
	server       *Server
	opts         Options
	ledger       *ledger.Store
	game         *game.Store
	catalog      *gamecatalog.Store
	authPool     *pgxpool.Pool
	authSchema   string
	ledgerPool   *pgxpool.Pool
	depositPool  *pgxpool.Pool
	withdrawPool *pgxpool.Pool
	gamePool     *pgxpool.Pool
	gameSchema   string
	lobbyPool    *pgxpool.Pool
	promoPool    *pgxpool.Pool
	agentPool    *pgxpool.Pool
	vipPool      *pgxpool.Pool

	responsiblePool *pgxpool.Pool
	notifyPool      *pgxpool.Pool
	rgClock         *rgTestClock
}

// rgTestClock lets responsible-gambling tests move time without touching the
// database clock.
type rgTestClock struct{ now time.Time }

// Now returns the clock's current time.
func (c *rgTestClock) Now() time.Time { return c.now }

// newTestEnv builds a gateway wired to isolated gw_* schemas. It fails (never
// skips) when PostgreSQL is unreachable: the README forbids skipped
// integration tests.
func newTestEnv(t *testing.T, cfg Config) *testEnv {
	t.Helper()
	ctx := context.Background()
	env := &testEnv{ctx: ctx}
	schemaSuffix := fmt.Sprintf("w27_%d_%d", os.Getpid(), testSchemaSequence.Add(1))
	schemaAuth := testSchemaAuth + "_" + schemaSuffix
	schemaLedger := testSchemaLedger + "_" + schemaSuffix
	schemaDeposit := testSchemaDeposit + "_" + schemaSuffix
	schemaWithdraw := testSchemaWithdraw + "_" + schemaSuffix
	schemaGame := testSchemaGame + "_" + schemaSuffix
	schemaLobby := testSchemaLobby + "_" + schemaSuffix
	schemaPromo := testSchemaPromo + "_" + schemaSuffix
	schemaAgent := testSchemaAgent + "_" + schemaSuffix
	schemaVIP := testSchemaVIP + "_" + schemaSuffix
	schemaResponsible := testSchemaResponsible + "_" + schemaSuffix
	schemaNotify := testSchemaNotify + "_" + schemaSuffix
	env.authSchema = schemaAuth

	authPool := mustPool(t, schemaAuth)
	ledgerPool := mustPool(t, schemaLedger)
	depositPool := mustPool(t, schemaDeposit)
	withdrawPool := mustPool(t, schemaWithdraw)
	gamePool := mustPool(t, schemaGame)
	lobbyPool := mustPool(t, schemaLobby)
	promoPool := mustPool(t, schemaPromo)
	agentPool := mustPool(t, schemaAgent+","+schemaGame)
	vipPool := mustPool(t, schemaVIP)
	responsiblePool := mustPool(t, schemaResponsible)
	notifyPool := mustPool(t, schemaNotify)
	t.Cleanup(func() {
		for _, target := range []struct {
			pool   *pgxpool.Pool
			schema string
		}{
			{notifyPool, schemaNotify},
			{responsiblePool, schemaResponsible},
			{vipPool, schemaVIP},
			{promoPool, schemaPromo},
			{lobbyPool, schemaLobby},
			{agentPool, schemaAgent},
			{gamePool, schemaGame},
			{withdrawPool, schemaWithdraw},
			{depositPool, schemaDeposit},
			{ledgerPool, schemaLedger},
			{authPool, schemaAuth},
		} {
			dropSchema(t, target.pool, target.schema)
		}
		authPool.Close()
		ledgerPool.Close()
		depositPool.Close()
		withdrawPool.Close()
		gamePool.Close()
		lobbyPool.Close()
		promoPool.Close()
		agentPool.Close()
		vipPool.Close()
		responsiblePool.Close()
		notifyPool.Close()
	})

	resetSchema(t, ctx, authPool, schemaAuth)
	applyMigrations(t, ctx, authPool, "../../db/auth/migrations/001_init.sql", "../../db/auth/migrations/002_kyc.sql", "../../db/auth/migrations/003_security.sql", "../../db/auth/migrations/004_kyc_files.sql", "../../db/auth/migrations/005_kyc_liveness.sql", "../../db/auth/migrations/006_kyc_index_hmac.sql", "../../db/auth/migrations/007_registration_idempotency.sql")

	resetSchema(t, ctx, ledgerPool, schemaLedger)
	applyMigrations(t, ctx, ledgerPool, "../../db/ledger/migrations/001_init.sql", "../../db/ledger/migrations/002_platform_subjects.sql")
	if _, err := ledgerPool.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1', 'test', 'CNY')`); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}

	resetSchema(t, ctx, depositPool, schemaDeposit)
	applyMigrations(t, ctx, depositPool, "../../db/deposit/migrations/001_init.sql", "../../db/deposit/migrations/002_diffs.sql", "../../db/deposit/migrations/003_channel_metadata.sql", "../../db/deposit/migrations/004_refunds.sql")
	if _, err := depositPool.Exec(ctx, `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
		VALUES ('bank_cn_01', 't1', 'bank_cn_01', 'bank', 'CNY', 100, 100000000)`); err != nil {
		t.Fatalf("seed channel: %v", err)
	}

	resetSchema(t, ctx, withdrawPool, schemaWithdraw)
	applyMigrations(t, ctx, withdrawPool, "../../db/withdraw/migrations/001_init.sql", "../../db/withdraw/migrations/002_payout.sql", "../../db/withdraw/migrations/003_payee_display.sql", "../../db/withdraw/migrations/004_payee_verifications.sql", "../../db/withdraw/migrations/005_withdraw_methods.sql", "../../db/withdraw/migrations/007_withdrawal_method_id.sql")

	resetSchema(t, ctx, gamePool, schemaGame)
	applyMigrations(t, ctx, gamePool, "../../db/game/migrations/001_init.sql", "../../db/game/migrations/002_settlements.sql", "../../db/game/migrations/003_tables.sql", "../../db/game/migrations/004_active_round_unique.sql", "../../db/game/migrations/005_table_names.sql", "../../db/game/migrations/006_recon_indexes.sql", "../../db/game/migrations/007_game_catalog.sql", "../../db/game/migrations/008_table_rounds.sql", "../../db/game/migrations/010_draws.sql", "../../db/game/migrations/011_tablegame_recovery.sql", "../../db/game/migrations/012_normalize_sicbo_game_id.sql", "../../db/game/migrations/013_canada28.sql", "../../db/game/migrations/014_aviator_racing.sql", "../../db/game/migrations/015_draws_table_queries.sql", "../../db/game/migrations/016_rg_wager_facts.sql")

	resetSchema(t, ctx, lobbyPool, schemaLobby)
	applyMigrations(t, ctx, lobbyPool, "../../db/lobby/migrations/001_init.sql", "../../db/lobby/migrations/002_seed_demo.sql", "../../db/lobby/migrations/003_game_metadata.sql")
	resetSchema(t, ctx, promoPool, schemaPromo)
	applyMigrations(t, ctx, promoPool, "../../db/promo/migrations/001_init.sql", "../../db/promo/migrations/002_turnover_events.sql", "../../db/promo/migrations/003_campaign_metadata.sql")
	resetSchema(t, ctx, agentPool, schemaAgent)
	applyMigrations(t, ctx, agentPool, "../../db/agent/migrations/001_init.sql")
	resetSchema(t, ctx, vipPool, schemaVIP)
	applyMigrations(t, ctx, vipPool, "../../db/vip/migrations/001_init.sql")
	if _, err := vipPool.Exec(ctx, `INSERT INTO vip_tiers (tenant_id, level, name, min_turnover_minor, rebate_bp) VALUES ('t1', 0, 'Regular', 0, 0)`); err != nil {
		t.Fatalf("seed vip tier: %v", err)
	}
	resetSchema(t, ctx, responsiblePool, schemaResponsible)
	applyMigrations(t, ctx, responsiblePool, "../../db/responsible/migrations/001_init.sql")

	resetSchema(t, ctx, notifyPool, schemaNotify)
	applyMigrations(t, ctx, notifyPool, "../../db/notify/migrations/001_init.sql")
	inbox, err := notify.NewInbox(notifyPool, schemaNotify)
	if err != nil {
		t.Fatal(err)
	}

	catalog, err := gamecatalog.NewStore(gamePool, gamecatalog.Config{Schema: schemaGame})
	if err != nil {
		t.Fatal(err)
	}
	rgClock := &rgTestClock{now: time.Now().UTC()}
	rgService, err := responsible.NewService(responsiblePool, gamePool, depositPool, responsible.Config{}, responsible.WithClock(rgClock))
	if err != nil {
		t.Fatalf("new responsible service: %v", err)
	}
	env.authPool = authPool
	env.ledger = ledger.NewStore(ledgerPool)
	env.catalog = catalog
	env.game = game.NewStore(gamePool, catalog).WithBetPolicy(rgService)
	env.ledgerPool = ledgerPool
	env.depositPool = depositPool
	env.withdrawPool = withdrawPool
	env.gamePool = gamePool
	env.gameSchema = schemaGame
	env.lobbyPool = lobbyPool
	env.promoPool = promoPool
	env.agentPool = agentPool
	env.vipPool = vipPool
	env.responsiblePool = responsiblePool
	env.notifyPool = notifyPool
	env.rgClock = rgClock
	authStore := auth.NewStore(authPool)
	callbackVerifier, err := deposit.NewCallbackVerifier(map[string]string{"bank_cn_01": testCallbackSecret})
	if err != nil {
		t.Fatal(err)
	}

	env.opts = Options{
		Config:           cfg,
		Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		Auth:             auth.NewService(authStore),
		AuthStore:        authStore,
		Ledger:           env.ledger,
		Deposit:          deposit.NewStore(depositPool).WithCreatePolicy(rgService),
		Withdraw:         withdraw.NewStore(withdrawPool),
		Game:             env.game,
		GameCatalog:      catalog,
		Lobby:            lobby.NewStore(lobbyPool),
		History:          history.NewStore(ledgerPool, depositPool, withdrawPool),
		Promo:            promo.NewStore(promoPool).WithClaimPolicy(rgService),
		Agent:            agent.NewStoreWithBets(agentPool, gamePool, "t1", agent.NewBetSource(gamePool)),
		VIP:              vip.NewStoreWithBets(vipPool, gamePool, "t1"),
		Compliance:       compliance.NewService(withdrawPool, compliance.Config{}, compliance.Sources{Wagering: promo.NewStore(promoPool)}),
		Responsible:      rgService,
		Inbox:            inbox,
		CallbackVerifier: callbackVerifier,
		Sessions:         NewSessionStore(authPool),
		Users:            NewUserStore(authPool),
		Wallets:          NewWalletStore(ledgerPool),
		Rounds:           NewRoundStore(gamePool),
		Bets:             NewBetStore(gamePool),
		Payees:           NewWithdrawalStore(withdrawPool),
		Ready:            []Pinger{authPool, ledgerPool, depositPool, withdrawPool, gamePool, lobbyPool, promoPool, agentPool, vipPool, responsiblePool, notifyPool},
	}
	srv, err := NewServer(env.opts)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	env.server = srv
	return env
}

// newTestEnvWithResponsible rebuilds the responsible-gambling service with a
// custom configuration and rebinds every gated store to it. Without the rebind
// the stores built by newTestEnv would keep the default-config service, so a
// custom SessionActiveWindow or HeartbeatMaxGap would never reach CheckBet or
// CheckDeposit.
func newTestEnvWithResponsible(t *testing.T, rgCfg responsible.Config) *testEnv {
	t.Helper()
	env := newTestEnv(t, testConfig())
	svc, err := responsible.NewService(env.responsiblePool, env.gamePool, env.depositPool, rgCfg, responsible.WithClock(env.rgClock))
	if err != nil {
		t.Fatalf("new responsible service: %v", err)
	}
	env.server.responsible = svc
	env.opts.Responsible = svc

	env.game = game.NewStore(env.gamePool, env.catalog).WithBetPolicy(svc)
	env.server.game = env.game
	env.opts.Game = env.game

	depositStore := deposit.NewStore(env.depositPool).WithCreatePolicy(svc)
	env.server.deposit = depositStore
	env.opts.Deposit = depositStore

	promoStore := promo.NewStore(env.promoPool).WithClaimPolicy(svc)
	env.server.promo = promoStore
	env.opts.Promo = promoStore

	// newTestEnv does not build a table-game store (draws and vault are required
	// together), but a test that attaches one must see the custom service too.
	if env.opts.TableGameRounds != nil {
		env.opts.TableGameRounds = tablegame.NewStore(env.gamePool,
			tablegame.WithGameCatalog(env.catalog), tablegame.WithBetPolicy(svc))
	}
	return env
}

func mustPool(t *testing.T, schema string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), testBaseDSN+"&search_path="+schema)
	if err != nil {
		t.Fatalf("connect %s: %v", schema, err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		pool.Close()
		t.Fatalf("postgres unreachable for %s: %v", schema, err)
	}
	return pool
}

func resetSchema(t *testing.T, ctx context.Context, pool *pgxpool.Pool, schema string) {
	t.Helper()
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE"); err != nil {
		t.Fatalf("drop schema %s: %v", schema, err)
	}
	if _, err := pool.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("create schema %s: %v", schema, err)
	}
}

func dropSchema(t *testing.T, pool *pgxpool.Pool, schema string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE"); err != nil {
		t.Errorf("drop schema %s: %v", schema, err)
	}
}

func applyMigrations(t *testing.T, ctx context.Context, pool *pgxpool.Pool, paths ...string) {
	t.Helper()
	for _, path := range paths {
		migration, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read migration %s: %v", path, err)
		}
		if _, err := pool.Exec(ctx, string(migration)); err != nil {
			t.Fatalf("apply migration %s: %v", path, err)
		}
	}
}

func (e *testEnv) request(t *testing.T, method, path string, body any, token string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(payload)
	}
	if path == "/v1/deposits/callback" && body != nil {
		timestamp, signature := deposit.SignCallback(testCallbackSecret, time.Now(), payload)
		cloned := make(map[string]string, len(headers)+2)
		for key, value := range headers {
			cloned[key] = value
		}
		cloned[deposit.CallbackTimestampHeader] = timestamp
		cloned[deposit.CallbackSignatureHeader] = signature
		headers = cloned
	}
	return e.requestWithReader(t, method, path, reader, token, headers)
}

func (e *testEnv) requestRaw(t *testing.T, method, path, raw, token string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return e.requestWithReader(t, method, path, bytes.NewReader([]byte(raw)), token, headers)
}

func (e *testEnv) requestWithReader(t *testing.T, method, path string, reader io.Reader, token string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.server.Handler().ServeHTTP(rec, req)
	return rec
}

func decodeData(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	data, ok := body["data"].(map[string]any)
	if !ok {
		t.Fatalf("response has no data object: %s", rec.Body.String())
	}
	return data
}

func decodeDataList(t *testing.T, rec *httptest.ResponseRecorder) []any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	data, ok := body["data"].([]any)
	if !ok {
		t.Fatalf("response data is not an array: %s", rec.Body.String())
	}
	return data
}

func assertWireMoney(t *testing.T, value any, amountMinor int64, currency string) {
	t.Helper()
	money, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("money = %#v, want object", value)
	}
	if money["amount_minor"] != float64(amountMinor) || money["currency"] != currency {
		t.Fatalf("money = %v, want amount_minor=%d currency=%s", money, amountMinor, currency)
	}
}

func decodeMeta(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	meta, ok := body["meta"].(map[string]any)
	if !ok {
		t.Fatalf("response has no meta object: %s", rec.Body.String())
	}
	return meta
}

func decodeError(t *testing.T, rec *httptest.ResponseRecorder) (code, message, requestID string) {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	code, _ = body["code"].(string)
	message, _ = body["message"].(string)
	requestID, _ = body["request_id"].(string)
	return code, message, requestID
}

// registerAndLogin creates a user in the default tenant and returns its bearer token.
func (e *testEnv) registerAndLogin(t *testing.T, username, password string) (token, userID string) {
	t.Helper()
	return e.registerAndLoginForTenant(t, "t1", username, password)
}

func (e *testEnv) registerAndLoginForTenant(t *testing.T, tenantID, username, password string) (token, userID string) {
	t.Helper()
	rec := e.request(t, http.MethodPost, "/v1/auth/register", map[string]any{
		"tenant_id": tenantID, "username": username, "password": password,
	}, "", map[string]string{"Idempotency-Key": "register-" + tenantID + "-" + username})
	if rec.Code != http.StatusCreated {
		t.Fatalf("register status = %d body=%s", rec.Code, rec.Body.String())
	}
	userID, _ = decodeData(t, rec)["user_id"].(string)
	if userID == "" {
		t.Fatalf("register returned no user_id: %s", rec.Body.String())
	}

	rec = e.request(t, http.MethodPost, "/v1/auth/login", map[string]any{
		"tenant_id": tenantID, "username": username, "password": password,
	}, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("login status = %d body=%s", rec.Code, rec.Body.String())
	}
	token, _ = decodeData(t, rec)["access_token"].(string)
	if token == "" {
		t.Fatalf("login returned no access_token: %s", rec.Body.String())
	}
	return token, userID
}

// fundWallet seeds available balance through the ledger, mirroring a channel
// deposit.
func (e *testEnv) fundWallet(t *testing.T, tenantID, userID, currency string, amount int64) {
	t.Helper()
	ctx := e.ctx
	accountID, err := e.ledger.CreateAccount(ctx, tenantID, userID, currency)
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	transit, err := e.ledger.EnsurePlatformAccount(ctx, tenantID, "CHANNEL_IN_TRANSIT", currency)
	if err != nil {
		t.Fatalf("transit account: %v", err)
	}
	if _, err := e.ledger.Post(ctx, ledger.PostParams{
		TenantID: tenantID, JournalNo: "seed:" + userID, BizType: "adjust", BizRef: userID, Currency: currency,
		OperatorType: 1, OperatorID: "test",
		Entries: []ledger.Entry{
			{AccountID: transit, Bucket: 1, Direction: "D", Amount: amount},
			{AccountID: accountID, Bucket: 1, Direction: "C", Amount: amount},
		},
	}); err != nil {
		t.Fatalf("seed balance: %v", err)
	}
}

func (e *testEnv) seedPayee(t *testing.T, userID string) {
	t.Helper()
	if _, err := e.withdrawPool.Exec(e.ctx, `
		INSERT INTO payee_accounts (id, tenant_id, user_id, name_hash, account_no_hash, verified)
		VALUES ('payee-1', 't1', $1, '\x00'::bytea, '\x00'::bytea, true)`, userID); err != nil {
		t.Fatalf("seed payee: %v", err)
	}
}

func (e *testEnv) seedRound(t *testing.T, roundID, tableID string, status int16) {
	t.Helper()
	if _, err := e.gamePool.Exec(e.ctx, `
		INSERT INTO game_catalog (tenant_id, game_id, name, category, rule_version, asset_key, sort_order)
		VALUES ('t1', 'game-1', 'Test Game', 'test', '1.0.0', 'game-1', 1000)
		ON CONFLICT (tenant_id, game_id) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.gamePool.Exec(e.ctx, `
		INSERT INTO game_tables (id, tenant_id, game_id, currency, min_bet_minor, max_bet_minor, status)
		VALUES ($1, 't1', 'game-1', 'CNY', 100, 100000000, 1)
		ON CONFLICT (id) DO NOTHING`, tableID); err != nil {
		t.Fatalf("seed table: %v", err)
	}
	if _, err := e.gamePool.Exec(e.ctx, `
		INSERT INTO rounds (id, tenant_id, table_id, kind, round_no, status, lock_at)
		VALUES ($1, 't1', $2, 1, 1, $3, now() + interval '1 hour')`,
		roundID, tableID, status); err != nil {
		t.Fatalf("seed round: %v", err)
	}
}

func testConfig() Config {
	cfg := DefaultConfig()
	cfg.RateLimits = api.RateLimitConfig{
		Tenant: api.RateLimit{RatePerSecond: 1000, Burst: 1000},
		User:   api.RateLimit{RatePerSecond: 1000, Burst: 1000},
		IP:     api.RateLimit{RatePerSecond: 1000, Burst: 1000},
	}
	return cfg
}
