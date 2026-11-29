package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"bcgame/internal/deposit"
	"bcgame/internal/gateway"
	"bcgame/internal/ledger"
	"bcgame/internal/promo"

	"github.com/jackc/pgx/v5/pgxpool"
)

const wiringDSNBase = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path="

func wiringPool(t *testing.T, schema string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), wiringDSNBase+schema)
	if err != nil {
		t.Fatalf("connect %s: %v", schema, err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		pool.Close()
		t.Fatalf("postgres unreachable for %s: %v", schema, err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func resetWiringSchema(t *testing.T, pool *pgxpool.Pool, schema string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("reset schema %s: %v", schema, err)
	}
}

func applyWiringMigration(t *testing.T, pool *pgxpool.Pool, path string) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read migration %s: %v", path, err)
	}
	if _, err := pool.Exec(context.Background(), string(body)); err != nil {
		t.Fatalf("apply migration %s: %v", path, err)
	}
}

// TestGatewayPromoWiring drives the composed gateway (the exact closures main
// ships) end to end: a credited deposit issues a promo grant, and a settled bet
// accrues turnover until the grant releases into the wallet.
func TestGatewayPromoWiring(t *testing.T) {
	t.Setenv("GAME_CATALOG_SCHEMA", "wrong_catalog_schema")
	t.Setenv("DEPOSIT_CALLBACK_SECRETS", `{"bank_cn_01":"wiring-secret"}`)
	ctx := context.Background()
	authPool := wiringPool(t, "gwcmd_auth")
	ledgerPool := wiringPool(t, "gwcmd_ledger")
	depositPool := wiringPool(t, "gwcmd_deposit")
	withdrawPool := wiringPool(t, "gwcmd_withdraw")
	gamePool := wiringPool(t, "gwcmd_game")
	promoPool := wiringPool(t, "gwcmd_promo")
	lobbyPool := wiringPool(t, "gwcmd_lobby")
	agentPool := wiringPool(t, "gwcmd_agent,gwcmd_game")
	vipPool := wiringPool(t, "gwcmd_vip")
	riskPool := wiringPool(t, "gwcmd_risk")
	t.Setenv("KYC_FILES_DIR", "")
	t.Setenv("KYC_INDEX_KEY", strings.Repeat("5a", 32))
	t.Setenv("PII_ENCRYPTION_KEYS", "")
	pools := map[string]*pgxpool.Pool{
		"auth": authPool, "ledger": ledgerPool, "deposit": depositPool,
		"withdraw": withdrawPool, "game": gamePool, "promo": promoPool,
		"lobby": lobbyPool, "agent": agentPool, "vip": vipPool, "risk": riskPool,
	}

	resetWiringSchema(t, authPool, "gwcmd_auth")
	for _, file := range []string{"001_init.sql", "002_kyc.sql", "003_security.sql", "004_kyc_files.sql", "005_kyc_liveness.sql", "006_kyc_index_hmac.sql"} {
		applyWiringMigration(t, authPool, "../../db/auth/migrations/"+file)
	}

	resetWiringSchema(t, ledgerPool, "gwcmd_ledger")
	applyWiringMigration(t, ledgerPool, "../../db/ledger/migrations/001_init.sql")
	applyWiringMigration(t, ledgerPool, "../../db/ledger/migrations/002_platform_subjects.sql")
	if _, err := ledgerPool.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1', 'wiring', 'CNY')`); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}

	resetWiringSchema(t, depositPool, "gwcmd_deposit")
	applyWiringMigration(t, depositPool, "../../db/deposit/migrations/001_init.sql")
	applyWiringMigration(t, depositPool, "../../db/deposit/migrations/002_diffs.sql")
	applyWiringMigration(t, depositPool, "../../db/deposit/migrations/003_channel_metadata.sql")
	applyWiringMigration(t, depositPool, "../../db/deposit/migrations/004_refunds.sql")
	if _, err := depositPool.Exec(ctx, `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
		VALUES ('bank_cn_01', 't1', 'bank_cn_01', 'bank', 'CNY', 100, 100000000)`); err != nil {
		t.Fatalf("seed channel: %v", err)
	}

	resetWiringSchema(t, withdrawPool, "gwcmd_withdraw")
	applyWiringMigration(t, withdrawPool, "../../db/withdraw/migrations/001_init.sql")
	applyWiringMigration(t, withdrawPool, "../../db/withdraw/migrations/002_payout.sql")
	applyWiringMigration(t, withdrawPool, "../../db/withdraw/migrations/003_payee_display.sql")
	applyWiringMigration(t, withdrawPool, "../../db/withdraw/migrations/004_payee_verifications.sql")
	applyWiringMigration(t, withdrawPool, "../../db/withdraw/migrations/005_withdraw_methods.sql")

	resetWiringSchema(t, gamePool, "gwcmd_game")
	applyWiringMigration(t, gamePool, "../../db/game/migrations/001_init.sql")
	applyWiringMigration(t, gamePool, "../../db/game/migrations/002_settlements.sql")
	applyWiringMigration(t, gamePool, "../../db/game/migrations/003_tables.sql")
	applyWiringMigration(t, gamePool, "../../db/game/migrations/004_active_round_unique.sql")
	applyWiringMigration(t, gamePool, "../../db/game/migrations/005_table_names.sql")
	applyWiringMigration(t, gamePool, "../../db/game/migrations/006_recon_indexes.sql")
	applyWiringMigration(t, gamePool, "../../db/game/migrations/007_game_catalog.sql")
	applyWiringMigration(t, gamePool, "../../db/game/migrations/008_table_rounds.sql")
	applyWiringMigration(t, gamePool, "../../db/game/migrations/009_slots.sql")
	applyWiringMigration(t, gamePool, "../../db/game/migrations/010_draws.sql")
	applyWiringMigration(t, gamePool, "../../db/game/migrations/011_tablegame_recovery.sql")
	applyWiringMigration(t, gamePool, "../../db/game/migrations/012_normalize_sicbo_game_id.sql")
	applyWiringMigration(t, gamePool, "../../db/game/migrations/013_canada28.sql")
	applyWiringMigration(t, gamePool, "../../db/game/migrations/014_aviator_racing.sql")
	applyWiringMigration(t, gamePool, "../../db/game/migrations/015_draws_table_queries.sql")
	if _, err := gamePool.Exec(ctx, `
		INSERT INTO game_catalog (tenant_id, game_id, name, category, rule_version, asset_key, sort_order)
		VALUES ('t1', 'game-1', 'Wiring Game', 'test', '1.0.0', 'game-1', 1000);
		INSERT INTO game_tables (id, tenant_id, game_id, currency, min_bet_minor, max_bet_minor, status, odds_config)
		VALUES ('table-1', 't1', 'game-1', 'CNY', 1, 1000000000, 1, '{}'::jsonb);
		INSERT INTO rounds (id, tenant_id, table_id, kind, round_no, status, lock_at)
		VALUES ('round-1', 't1', 'table-1', 1, 1, 2, now() + interval '1 hour')`); err != nil {
		t.Fatalf("seed game round: %v", err)
	}

	resetWiringSchema(t, promoPool, "gwcmd_promo")
	applyWiringMigration(t, promoPool, "../../db/promo/migrations/001_init.sql")
	applyWiringMigration(t, promoPool, "../../db/promo/migrations/002_turnover_events.sql")
	applyWiringMigration(t, promoPool, "../../db/promo/migrations/003_campaign_metadata.sql")
	now := time.Now().UTC()
	rules := `{"trigger":{"min_amount_minor":1,"max_amount_minor":0},
		"reward":{"calc":"fixed","fixed_minor":500,"max_reward_minor":500},
		"constraint":{"turnover_multiple":2,"expire_seconds":3600}}`
	if _, err := promoPool.Exec(ctx, `
		INSERT INTO promo_campaigns (id, tenant_id, code, type, status, rules, per_user_limit, start_at, end_at)
		VALUES ('wiring-reload', 't1', 'wiring-reload', 2, 3, $1::jsonb, 1, $2, $3)`,
		rules, now.Add(-time.Hour), now.Add(24*time.Hour)); err != nil {
		t.Fatalf("seed campaign: %v", err)
	}

	resetWiringSchema(t, lobbyPool, "gwcmd_lobby")
	applyWiringMigration(t, lobbyPool, "../../db/lobby/migrations/001_init.sql")
	applyWiringMigration(t, lobbyPool, "../../db/lobby/migrations/002_seed_demo.sql")
	applyWiringMigration(t, lobbyPool, "../../db/lobby/migrations/003_game_metadata.sql")
	resetWiringSchema(t, agentPool, "gwcmd_agent")
	applyWiringMigration(t, agentPool, "../../db/agent/migrations/001_init.sql")
	resetWiringSchema(t, vipPool, "gwcmd_vip")
	applyWiringMigration(t, vipPool, "../../db/vip/migrations/001_init.sql")
	resetWiringSchema(t, riskPool, "gwcmd_risk")
	applyWiringMigration(t, riskPool, "../../db/risk/migrations/001_init.sql")
	applyWiringMigration(t, riskPool, "../../db/risk/migrations/002_rule_soft_delete.sql")

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	gw, depositStore, gameStore, err := buildGateway(gateway.DefaultConfig(), logger, pools)
	if err != nil {
		t.Fatalf("buildGateway: %v", err)
	}
	catalogRec := httptest.NewRecorder()
	catalogReq := httptest.NewRequest(http.MethodGet, "/v1/games", nil)
	gw.Handler().ServeHTTP(catalogRec, catalogReq)
	if catalogRec.Code != http.StatusOK {
		t.Fatalf("catalog must follow game pool schema, not GAME_CATALOG_SCHEMA: status=%d body=%s", catalogRec.Code, catalogRec.Body.String())
	}
	for _, probe := range []struct{ method, path string }{
		{http.MethodGet, "/v1/baccarat/tables/missing/rounds/current"},
		{http.MethodGet, "/v1/dragon-tiger/tables/missing/rounds/current"},
		{http.MethodPost, "/v1/admin/table-games/baccarat/tables/missing/rounds"},
		{http.MethodPost, "/v1/admin/table-games/dragon-tiger/rounds/missing/preview"},
		{http.MethodPost, "/v1/slots/spins"},
		{http.MethodGet, "/v1/slots/spins/missing"},
		{http.MethodGet, "/v1/aviator/rounds/missing"},
		{http.MethodPost, "/v1/aviator/rounds/missing/bets"},
		{http.MethodGet, "/v1/racing/rounds/missing"},
		{http.MethodPost, "/v1/racing/rounds/missing/bets"},
	} {
		rec := httptest.NewRecorder()
		gw.Handler().ServeHTTP(rec, httptest.NewRequest(probe.method, probe.path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("production game route %s status=%d body=%s, want authenticated route (401)", probe.path, rec.Code, rec.Body.String())
		}
	}
	// RegisterSlotRoutes materializes the default rule sets on assembly, so the
	// public configuration route must resolve without any manual seeding.
	slotRec := httptest.NewRecorder()
	gw.Handler().ServeHTTP(slotRec, httptest.NewRequest(http.MethodGet, "/v1/slots/configs/fruit-machine", nil))
	if slotRec.Code != http.StatusOK {
		t.Fatalf("slot default config must materialize at assembly: status=%d body=%s", slotRec.Code, slotRec.Body.String())
	}
	lg := ledger.NewStore(ledgerPool)

	orderID, err := depositStore.CreateDepositOrder(ctx, "t1", "u1", "bank_cn_01", "CNY", 1000, "wiring-deposit")
	if err != nil {
		t.Fatalf("create deposit order: %v", err)
	}
	callback, _ := json.Marshal(map[string]any{
		"tenant_id": "t1", "channel_id": "bank_cn_01", "channel_order_id": "chan-1",
		"order_id": orderID, "event_type": "paid", "amount_minor": 1000,
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/deposits/callback", strings.NewReader(string(callback)))
	timestamp, signature := deposit.SignCallback("wiring-secret", time.Now(), callback)
	req.Header.Set(deposit.CallbackTimestampHeader, timestamp)
	req.Header.Set(deposit.CallbackSignatureHeader, signature)
	req.Header.Set("Content-Type", "application/json")
	gw.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("deposit callback = %d, body=%s", rec.Code, rec.Body.String())
	}

	var grantID string
	var grantStatus int16
	if err := promoPool.QueryRow(ctx, `
		SELECT id, status FROM promo_grants
		WHERE tenant_id = 't1' AND user_id = 'u1' AND campaign_id = 'wiring-reload'`).Scan(&grantID, &grantStatus); err != nil {
		t.Fatalf("deposit callback issued no grant: %v", err)
	}
	if grantStatus != promo.GrantStatusIssued {
		t.Fatalf("grant status = %d, want issued", grantStatus)
	}

	walletID, err := lg.CreateAccount(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatalf("wallet: %v", err)
	}
	available, frozen, _, bonusLocked, err := lg.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatalf("balance: %v", err)
	}
	if available != 1000 || frozen != 0 || bonusLocked != 500 {
		t.Fatalf("after deposit available=%d frozen=%d locked=%d, want 1000/0/500", available, frozen, bonusLocked)
	}

	betID, err := gameStore.PlaceBet(ctx, lg, "t1", "u1", "round-1", "game-1", "table-1", "CNY",
		1000, "2.00", "main.player", "player", "wiring-bet-1")
	if err != nil {
		t.Fatalf("place bet: %v", err)
	}
	if err := gameStore.SettleBet(ctx, lg, "t1", betID, false, 0); err != nil {
		t.Fatalf("settle bet: %v", err)
	}

	var required, accrued int64
	var wageringStatus int16
	if err := promoPool.QueryRow(ctx, `
		SELECT required_minor, accrued_minor, status FROM promo_wagering WHERE grant_id = $1`, grantID).
		Scan(&required, &accrued, &wageringStatus); err != nil {
		t.Fatalf("wagering row: %v", err)
	}
	if required != 1000 || accrued != 1000 || wageringStatus != promo.WageringStatusCompleted {
		t.Fatalf("wagering = %d/%d/%d, want 1000/1000/completed", required, accrued, wageringStatus)
	}
	var events int
	if err := promoPool.QueryRow(ctx, `
		SELECT count(*) FROM promo_turnover_events WHERE tenant_id = 't1' AND bet_id = $1`, betID).Scan(&events); err != nil || events != 1 {
		t.Fatalf("turnover events = %d, err=%v, want 1", events, err)
	}

	available, frozen, _, bonusLocked, err = lg.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatalf("balance after release: %v", err)
	}
	if available != 500 || frozen != 0 || bonusLocked != 0 {
		t.Fatalf("after release available=%d frozen=%d locked=%d, want 500/0/0", available, frozen, bonusLocked)
	}
}
