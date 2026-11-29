package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"bcgame/internal/admin"
	"bcgame/internal/draw"
	"bcgame/internal/tablegame"

	"github.com/jackc/pgx/v5/pgxpool"
)

type sicBoTestEnv struct {
	*testEnv
	tables *tablegame.Store
	draws  *draw.Store
	vault  *draw.Vault
}

func newSicBoTestEnv(t *testing.T) sicBoTestEnv {
	t.Helper()
	cfg := testConfig()
	cfg.AdminToken = "sicbo-admin-token"
	cfg.AdminActor = "sicbo-admin"
	env := newTestEnv(t, cfg)
	adminStore, err := admin.NewStore(env.gamePool, admin.Config{
		DepositSchema:  env.depositPool.Config().ConnConfig.RuntimeParams["search_path"],
		WithdrawSchema: env.withdrawPool.Config().ConnConfig.RuntimeParams["search_path"],
		GameSchema:     env.gamePool.Config().ConnConfig.RuntimeParams["search_path"],
		AuthSchema:     env.authSchema,
		AuditSchema:    env.authSchema,
	})
	if err != nil {
		t.Fatalf("new admin store: %v", err)
	}
	applyMigrations(t, env.ctx, env.gamePool,
		"../../db/game/migrations/008_table_rounds.sql",
		"../../db/game/migrations/010_draws.sql",
		"../../db/game/migrations/011_tablegame_recovery.sql",
		"../../db/game/migrations/015_draws_table_queries.sql",
	)
	if _, err := env.gamePool.Exec(env.ctx, `
		INSERT INTO game_tables
			(id, tenant_id, game_id, currency, min_bet_minor, max_bet_minor, status, odds_config)
		VALUES ('sicbo-table', 't1', 'sicbo', 'CNY', 100, 1000000, 1, '{}'::jsonb)`); err != nil {
		t.Fatalf("seed sic-bo table: %v", err)
	}

	tables := tablegame.NewStore(env.gamePool)
	draws, err := draw.NewStore(env.gamePool)
	if err != nil {
		t.Fatalf("new draw store: %v", err)
	}
	vault, err := draw.NewVault(draws, draw.VaultConfig{PasswordHash: "sicbo-vault-secret"})
	if err != nil {
		t.Fatalf("new draw vault: %v", err)
	}
	mux := http.NewServeMux()
	env.server.routes(mux)
	if err := RegisterSicBoRoutes(env.server, mux, SicBoDependencies{
		Tables: tables,
		Draws:  draws,
		Vault:  vault,
		Admin:  adminStore,
	}); err != nil {
		t.Fatalf("register sic-bo routes: %v", err)
	}
	env.server.handler = mux
	return sicBoTestEnv{testEnv: env, tables: tables, draws: draws, vault: vault}
}

func (e sicBoTestEnv) createRound(t *testing.T, token string) map[string]any {
	t.Helper()
	rec := e.request(t, http.MethodPost, "/v1/sicbo/rounds", map[string]any{
		"table_id": "sicbo-table",
		"game_id":  "sicbo",
	}, token, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create sic-bo round status = %d body=%s", rec.Code, rec.Body.String())
	}
	return decodeData(t, rec)
}

func TestSicBoCreateSealsResultAndOrdinaryReadsHideIt(t *testing.T) {
	env := newSicBoTestEnv(t)
	token, _ := env.registerAndLogin(t, "sicbo_create", "Str0ng!Passw0rd")

	created := env.createRound(t, token)
	roundID, _ := created["id"].(string)
	if roundID == "" || created["status"] != "betting_open" || created["round_status"] != "open" {
		t.Fatalf("unexpected created round: %v", created)
	}
	commitment, _ := created["commitment"].(string)
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(commitment) {
		t.Fatalf("commitment = %q, want HMAC-SHA256 hex", commitment)
	}
	assertNoSicBoResult(t, created)

	tx, err := env.gamePool.Begin(env.ctx)
	if err != nil {
		t.Fatalf("begin sealed result read: %v", err)
	}
	defer tx.Rollback(env.ctx)
	if _, err := tx.Exec(env.ctx, `SET LOCAL draw.vault_access = 'on'`); err != nil {
		t.Fatalf("enable vault read: %v", err)
	}
	var sealed string
	if err := tx.QueryRow(env.ctx, `SELECT result FROM draw_results WHERE draw_id = $1`, roundID).Scan(&sealed); err != nil {
		t.Fatalf("read sealed result: %v", err)
	}
	var drawValue tablegame.Draw
	if err := json.Unmarshal([]byte(sealed), &drawValue); err != nil {
		t.Fatalf("sealed result is not a tablegame draw: %q: %v", sealed, err)
	}
	if drawValue.Dice == [3]int{} {
		t.Fatalf("sealed result has no dice: %q", sealed)
	}
	if err := tx.Commit(env.ctx); err != nil {
		t.Fatalf("commit sealed result read: %v", err)
	}

	rec := env.request(t, http.MethodGet, "/v1/sicbo/rounds/current?table_id=sicbo-table", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("current status = %d body=%s", rec.Code, rec.Body.String())
	}
	current := decodeData(t, rec)
	if current["id"] != roundID || current["commitment"] != commitment {
		t.Fatalf("unexpected current round: %v", current)
	}
	assertNoSicBoResult(t, current)

	rec = env.request(t, http.MethodGet, "/v1/sicbo/results/"+roundID, nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("result status = %d body=%s", rec.Code, rec.Body.String())
	}
	result := decodeData(t, rec)
	if result["id"] != roundID || result["status"] != "betting_open" || result["commitment"] != commitment {
		t.Fatalf("unexpected pre-close result: %v", result)
	}
	assertNoSicBoResult(t, result)
}

func TestSicBoBetUsesTablegameValidationAndLedgerFreeze(t *testing.T) {
	env := newSicBoTestEnv(t)
	token, userID := env.registerAndLogin(t, "sicbo_bet", "Str0ng!Passw0rd")
	env.fundWallet(t, "t1", userID, "CNY", 10000)
	created := env.createRound(t, token)
	roundID := created["id"].(string)

	body := map[string]any{
		"round_id":     roundID,
		"selection":    "大",
		"amount_minor": 1000,
	}
	headers := map[string]string{"Idempotency-Key": "sicbo-bet-1"}
	rec := env.request(t, http.MethodPost, "/v1/sicbo/bets", body, token, headers)
	if rec.Code != http.StatusCreated {
		t.Fatalf("place bet status = %d body=%s", rec.Code, rec.Body.String())
	}
	bet := decodeData(t, rec)
	betID, _ := bet["bet_id"].(string)
	if betID == "" || bet["status"] != "ACCEPTED" {
		t.Fatalf("unexpected bet: %v", bet)
	}
	assertWireMoney(t, bet["total_stake"], 1000, "CNY")

	rec = env.request(t, http.MethodPost, "/v1/sicbo/bets", body, token, headers)
	if rec.Code != http.StatusCreated || decodeData(t, rec)["bet_id"] != betID {
		t.Fatalf("idempotent replay status = %d body=%s", rec.Code, rec.Body.String())
	}
	if available, frozen := walletBuckets(t, env.testEnv, token, "CNY"); available != 9000 || frozen != 1000 {
		t.Fatalf("after bet available=%v frozen=%v, want 9000/1000", available, frozen)
	}

	rec = env.request(t, http.MethodPost, "/v1/sicbo/bets", map[string]any{
		"round_id": roundID, "selection": "triple", "amount_minor": 1000,
	}, token, map[string]string{"Idempotency-Key": "sicbo-bet-invalid"})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid selection status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestSicBoVaultPreviewRequiresAdminPermissionAndHidesFromPlayers(t *testing.T) {
	env := newSicBoTestEnv(t)
	token, userID := env.registerAndLogin(t, "sicbo_vault", "Str0ng!Passw0rd")
	created := env.createRound(t, token)
	roundID := created["id"].(string)
	body := map[string]any{
		"password": "sicbo-vault-secret",
		"reason":   "verify integration",
		"actor":    "forged-player-actor",
	}

	rec := env.request(t, http.MethodPost, "/v1/sicbo/rounds/"+roundID+"/vault-preview", body, token, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("player vault-preview route must not exist, status = %d body=%s", rec.Code, rec.Body.String())
	}
	var audits int
	if err := env.gamePool.QueryRow(env.ctx, `SELECT count(*) FROM draw_vault_audits WHERE draw_id=$1`, roundID).Scan(&audits); err != nil || audits != 0 {
		t.Fatalf("player preview audits = %d, %v; want 0", audits, err)
	}

	rec = env.request(t, http.MethodPost, "/v1/admin/draws/"+roundID+"/vault-preview", body, "wrong-admin-token", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong admin token status = %d body=%s", rec.Code, rec.Body.String())
	}
	adminPath := "/v1/admin/draws/" + roundID + "/vault-preview?tenant_id=t1"
	body["password"] = "wrong"
	rec = env.request(t, http.MethodPost, adminPath, body, env.server.cfg.AdminToken, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong vault password status = %d body=%s", rec.Code, rec.Body.String())
	}

	body["password"] = "sicbo-vault-secret"
	rec = env.request(t, http.MethodPost, adminPath, body, env.server.cfg.AdminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin vault preview status = %d body=%s", rec.Code, rec.Body.String())
	}
	preview := decodeData(t, rec)
	resultText, _ := preview["result"].(string)
	if resultText == "" || preview["server_seed"] == "" || preview["nonce"] == "" {
		t.Fatalf("admin vault preview did not reveal sealed result: %v", preview)
	}
	watermark, _ := preview["watermark"].(map[string]any)
	if watermark["ttl_seconds"] != float64(60) || watermark["text"] == "" {
		t.Fatalf("unexpected vault watermark: %v", watermark)
	}

	var actor, outcome string
	if err := env.gamePool.QueryRow(env.ctx, `
		SELECT actor, outcome FROM draw_vault_audits
		WHERE tenant_id = 't1' AND draw_id = $1
		ORDER BY id DESC LIMIT 1`, roundID).Scan(&actor, &outcome); err != nil {
		t.Fatalf("read vault audit: %v", err)
	}
	if actor != env.server.cfg.AdminActor || actor == userID || actor == "forged-player-actor" || outcome != "success" {
		t.Fatalf("vault audit actor/outcome = %q/%q, want authenticated admin actor/success", actor, outcome)
	}

	rec = env.request(t, http.MethodGet, "/v1/sicbo/results/"+roundID, nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("ordinary result status = %d body=%s", rec.Code, rec.Body.String())
	}
	assertNoSicBoResult(t, decodeData(t, rec))
}

func TestSicBoVaultPreviewRequiresReportsViewPermission(t *testing.T) {
	env := newSicBoTestEnv(t)
	schema := env.gamePool.Config().ConnConfig.RuntimeParams["search_path"]
	if _, err := env.gamePool.Exec(env.ctx, `CREATE SCHEMA `+schema+`_rbac`); err != nil {
		t.Fatal(err)
	}
	rbacConfig, err := pgxpool.ParseConfig(testBaseDSN)
	if err != nil {
		t.Fatal(err)
	}
	rbacConfig.ConnConfig.RuntimeParams["search_path"] = schema + "_rbac"
	rbacPool, err := pgxpool.NewWithConfig(env.ctx, rbacConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		rbacPool.Close()
		if _, err := env.gamePool.Exec(context.Background(), `DROP SCHEMA IF EXISTS `+schema+`_rbac CASCADE`); err != nil {
			t.Errorf("drop rbac schema: %v", err)
		}
	})
	applyMigrations(t, env.ctx, rbacPool, "../../db/admin/migrations/001_rbac.sql")
	if _, err := rbacPool.Exec(env.ctx, `
		INSERT INTO admin_users (username) VALUES ('sicbo-admin');
		INSERT INTO roles (tenant_id, code, name) VALUES ('t1', 'viewer', 'Viewer');
		INSERT INTO role_permissions (tenant_id, role_id, permission_code)
		SELECT 't1', id, 'reports.view' FROM roles WHERE code='viewer';`); err != nil {
		t.Fatal(err)
	}
	adminStore, err := admin.NewStore(env.gamePool, admin.Config{
		DepositSchema: schema, WithdrawSchema: schema, GameSchema: schema,
		AuthSchema: env.authSchema, AuditSchema: env.authSchema, AdminSchema: schema + "_rbac",
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	env.server.routes(mux)
	if err := RegisterSicBoRoutes(env.server, mux, SicBoDependencies{
		Tables: env.tables, Draws: env.draws, Vault: env.vault, Admin: adminStore,
	}); err != nil {
		t.Fatal(err)
	}
	env.server.handler = mux
	token, _ := env.registerAndLogin(t, "sicbo_rbac", "Str0ng!Passw0rd")
	roundID := env.createRound(t, token)["id"].(string)
	body := map[string]any{"password": "sicbo-vault-secret", "reason": "rbac verification"}
	path := "/v1/admin/draws/" + roundID + "/vault-preview?tenant_id=t1"
	rec := env.request(t, http.MethodPost, path, body, env.server.cfg.AdminToken, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("admin without reports.view status = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := rbacPool.Exec(env.ctx, `INSERT INTO admin_user_roles
		SELECT 't1', u.id, r.id FROM admin_users u, roles r
		WHERE u.username='sicbo-admin' AND r.code='viewer'`); err != nil {
		t.Fatal(err)
	}
	rec = env.request(t, http.MethodPost, path, body, env.server.cfg.AdminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin with reports.view status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestSicBoDuplicateRoundAndActiveRoundReturnConflict(t *testing.T) {
	env := newSicBoTestEnv(t)
	token, _ := env.registerAndLogin(t, "sicbo_duplicate", "Str0ng!Passw0rd")
	created := env.createRound(t, token)
	duplicateRoundNo := int64(created["round_no"].(float64))
	for _, roundNo := range []int64{duplicateRoundNo, time.Now().UnixNano()} {
		rec := env.request(t, http.MethodPost, "/v1/sicbo/rounds", map[string]any{
			"table_id": "sicbo-table", "game_id": "sicbo", "round_no": roundNo,
		}, token, nil)
		if rec.Code != http.StatusConflict {
			t.Fatalf("duplicate/active round status = %d body=%s", rec.Code, rec.Body.String())
		}
		if code, _, _ := decodeError(t, rec); code != "ROUND_ALREADY_EXISTS" {
			t.Fatalf("duplicate/active round code = %q, want ROUND_ALREADY_EXISTS", code)
		}
	}
}

func TestSicBoDueRoundSettlesRevealedResultAndCreatesNextRound(t *testing.T) {
	env := newSicBoTestEnv(t)
	token, userID := env.registerAndLogin(t, "sicbo_settle", "Str0ng!Passw0rd")
	env.fundWallet(t, "t1", userID, "CNY", 10000)
	roundID := env.seedDueSicBoRound(t, userID, "settle", 1, time.Now().UTC().Add(-time.Minute))
	for attempt := 0; attempt < 2; attempt++ {
		rec := env.request(t, http.MethodGet, "/v1/sicbo/results/"+roundID, nil, token, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("due result status = %d body=%s", rec.Code, rec.Body.String())
		}
		result := decodeData(t, rec)
		if result["result"] != `{"dice":[4,3,4]}` || result["round_status"] != "settled" || result["status"] != "settled" {
			t.Fatalf("due round did not settle original reveal: %v", result)
		}
		if available, frozen := walletBuckets(t, env.testEnv, token, "CNY"); available != 11000 || frozen != 0 {
			t.Fatalf("after due round available/frozen = %v/%v, want 11000/0", available, frozen)
		}
	}
	var journals int
	if err := env.ledgerPool.QueryRow(env.ctx, `SELECT count(*) FROM ledger_idempotency WHERE journal_no LIKE 'tablegame:settle:%'`).Scan(&journals); err != nil || journals != 1 {
		t.Fatalf("settlement journals = %d, %v; want 1", journals, err)
	}

	for attempt := 0; attempt < 3; attempt++ {
		rec := env.request(t, http.MethodGet, "/v1/sicbo/rounds/current?table_id=sicbo-table", nil, token, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("next current status = %d body=%s", rec.Code, rec.Body.String())
		}
		current := decodeData(t, rec)
		if current["id"] == roundID || current["round_status"] != "open" || current["status"] != "betting_open" {
			t.Fatalf("active round did not advance: %v", current)
		}
		assertNoSicBoResult(t, current)
	}
	var active int
	if err := env.gamePool.QueryRow(env.ctx, `SELECT count(*) FROM table_rounds WHERE table_id='sicbo-table' AND status IN ('open','locked','drawing')`).Scan(&active); err != nil || active != 1 {
		t.Fatalf("active table rounds = %d, %v; want 1", active, err)
	}
}

func TestSicBoCurrentRoundRecoversOrphanedActiveRound(t *testing.T) {
	env := newSicBoTestEnv(t)
	token, userID := env.registerAndLogin(t, "sicbo_orphan_round", "Str0ng!Passw0rd")
	env.fundWallet(t, "t1", userID, "CNY", 10000)
	roundID := env.seedDueSicBoRound(t, userID, "orphan", 1, time.Now().UTC().Add(-time.Minute))
	rec := env.request(t, http.MethodGet, "/v1/sicbo/results/"+roundID, nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("settle first round: %d body=%s", rec.Code, rec.Body.String())
	}
	now := time.Now().UTC()
	if _, err := env.tables.CreateRound(env.ctx, tablegame.RoundSpec{
		ID: "orphan-active", TenantID: "t1", TableID: "sicbo-table", GameID: "sicbo", RoundNo: 2,
		OpenedAt: now.Add(-time.Minute), LockAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.tables.OpenRound(env.ctx, "t1", "orphan-active"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.tables.PlaceBet(env.ctx, env.ledger, "t1", "orphan-active", tablegame.BetRequest{
		UserID: userID, Selection: "big", StakeMinor: 1000, IdempotencyKey: "orphan-bet",
	}); err != nil {
		t.Fatal(err)
	}
	rec = env.request(t, http.MethodGet, "/v1/sicbo/rounds/current?table_id=sicbo-table", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("recover orphan active round: %d body=%s", rec.Code, rec.Body.String())
	}
	current := decodeData(t, rec)
	if current["id"] == "orphan-active" || current["round_status"] != "open" {
		t.Fatalf("orphan round was not replaced: %v", current)
	}
	orphan, err := env.tables.GetRound(env.ctx, "t1", "orphan-active")
	if err != nil || orphan.Status != tablegame.StatusVoided {
		t.Fatalf("orphan round = %+v, %v; want voided", orphan, err)
	}
	if available, frozen := walletBuckets(t, env.testEnv, token, "CNY"); available != 11000 || frozen != 0 {
		t.Fatalf("orphan bet refund balance = %v/%v, want 11000/0", available, frozen)
	}
}

func TestSicBoSettlementRecoversAfterGameCommitFailure(t *testing.T) {
	env := newSicBoTestEnv(t)
	token, userID := env.registerAndLogin(t, "sicbo_crash", "Str0ng!Passw0rd")
	env.fundWallet(t, "t1", userID, "CNY", 10000)
	roundID := env.seedDueSicBoRound(t, userID, "crash", 1, time.Now().UTC().Add(-time.Minute))
	if _, err := env.gamePool.Exec(env.ctx, `
		CREATE FUNCTION reject_sicbo_settled() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'injected settlement commit failure'; END; $$;
		CREATE TRIGGER reject_sicbo_settled BEFORE UPDATE OF status ON table_rounds
		FOR EACH ROW WHEN (NEW.status = 'settled') EXECUTE FUNCTION reject_sicbo_settled();`); err != nil {
		t.Fatal(err)
	}
	rec := env.request(t, http.MethodGet, "/v1/sicbo/results/"+roundID, nil, token, nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("injected settlement failure status = %d body=%s", rec.Code, rec.Body.String())
	}
	if available, frozen := walletBuckets(t, env.testEnv, token, "CNY"); available != 11000 || frozen != 0 {
		t.Fatalf("ledger payout should survive game commit failure, got %v/%v", available, frozen)
	}
	if _, err := env.gamePool.Exec(env.ctx, `DROP TRIGGER reject_sicbo_settled ON table_rounds; DROP FUNCTION reject_sicbo_settled();`); err != nil {
		t.Fatal(err)
	}
	rec = env.request(t, http.MethodGet, "/v1/sicbo/results/"+roundID, nil, token, nil)
	if rec.Code != http.StatusOK || decodeData(t, rec)["round_status"] != "settled" {
		t.Fatalf("recovered settlement status = %d body=%s", rec.Code, rec.Body.String())
	}
	var journals int
	if err := env.ledgerPool.QueryRow(env.ctx, `SELECT count(*) FROM ledger_idempotency WHERE journal_no LIKE 'tablegame:settle:%'`).Scan(&journals); err != nil || journals != 1 {
		t.Fatalf("recovered settlement journals = %d, %v; want 1", journals, err)
	}
	if available, frozen := walletBuckets(t, env.testEnv, token, "CNY"); available != 11000 || frozen != 0 {
		t.Fatalf("after recovery available/frozen = %v/%v, want 11000/0", available, frozen)
	}
}

func TestSicBoBeforeDrawAtClosesBettingWithoutRevealingOrSettling(t *testing.T) {
	env := newSicBoTestEnv(t)
	token, userID := env.registerAndLogin(t, "sicbo_wait", "Str0ng!Passw0rd")
	env.fundWallet(t, "t1", userID, "CNY", 10000)
	roundID := env.seedDueSicBoRound(t, userID, "wait", 1, time.Now().UTC().Add(time.Hour))
	rec := env.request(t, http.MethodGet, "/v1/sicbo/results/"+roundID, nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("waiting result status = %d body=%s", rec.Code, rec.Body.String())
	}
	result := decodeData(t, rec)
	if result["status"] != "betting_closed" || result["round_status"] != "locked" {
		t.Fatalf("before draw_at state = %v", result)
	}
	assertNoSicBoResult(t, result)
}

func (e sicBoTestEnv) seedDueSicBoRound(t *testing.T, userID, suffix string, roundNo int64, drawAt time.Time) string {
	t.Helper()
	roundID := "sicbo-due-" + suffix
	now := time.Now().UTC()
	if _, err := e.draws.CreateDraw(e.ctx, draw.CreateDrawInput{
		ID: roundID, TenantID: "t1", GameID: "sicbo", TableID: "sicbo-table",
		PeriodNo: roundNo, RoundNo: roundNo, Result: `{"dice":[4,3,4]}`,
		BettingOpensAt: now.Add(-3 * time.Minute), BettingClosesAt: now.Add(-2 * time.Minute), DrawAt: drawAt,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.tables.CreateRound(e.ctx, tablegame.RoundSpec{
		ID: roundID, TenantID: "t1", TableID: "sicbo-table", GameID: "sicbo", RoundNo: roundNo,
		OpenedAt: now.Add(-3 * time.Minute), LockAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.tables.OpenRound(e.ctx, "t1", roundID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.tables.PlaceBet(e.ctx, e.ledger, "t1", roundID, tablegame.BetRequest{
		UserID: userID, Selection: "big", StakeMinor: 1000, IdempotencyKey: "bet-" + suffix,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.gamePool.Exec(e.ctx, `UPDATE table_rounds SET lock_at=now()-interval '2 minutes', draw_at=$2 WHERE id=$1`, roundID, drawAt); err != nil {
		t.Fatal(err)
	}
	return roundID
}

func TestSicBoResultAndRoadUseTablegameOutcomeForTriple(t *testing.T) {
	env := newSicBoTestEnv(t)
	token, _ := env.registerAndLogin(t, "sicbo_result", "Str0ng!Passw0rd")
	ctx := context.Background()
	now := time.Now().UTC()
	roundID := "sicbo-triple"
	resultText := `{"dice":[6,6,6]}`
	if _, err := env.draws.CreateDraw(ctx, draw.CreateDrawInput{
		ID: roundID, TenantID: "t1", GameID: "sicbo", TableID: "sicbo-table",
		PeriodNo: 1, RoundNo: 1, Result: resultText,
		BettingOpensAt: now.Add(-3 * time.Minute), BettingClosesAt: now.Add(-2 * time.Minute), DrawAt: now.Add(-time.Minute),
	}); err != nil {
		t.Fatalf("create past draw: %v", err)
	}
	if _, err := env.tables.CreateRound(ctx, tablegame.RoundSpec{
		ID: roundID, TenantID: "t1", TableID: "sicbo-table", GameID: "sicbo", RoundNo: 1,
		OpenedAt: now.Add(-3 * time.Minute), LockAt: now.Add(-2 * time.Minute), DrawAt: now.Add(-time.Minute),
	}); err != nil {
		t.Fatalf("create past table round: %v", err)
	}
	if _, err := env.tables.OpenRound(ctx, "t1", roundID); err != nil {
		t.Fatalf("open past table round: %v", err)
	}

	rec := env.request(t, http.MethodGet, "/v1/sicbo/results/"+roundID, nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("result status = %d body=%s", rec.Code, rec.Body.String())
	}
	result := decodeData(t, rec)
	if result["status"] != "settled" || result["result"] != resultText {
		t.Fatalf("unexpected published result: %v", result)
	}
	outcome, _ := result["outcome"].(map[string]any)
	if outcome["sum"] != float64(18) || outcome["triple"] != true || outcome["winner"] != "big" {
		t.Fatalf("unexpected tablegame outcome: %v", outcome)
	}

	rec = env.request(t, http.MethodGet, "/v1/sicbo/road?table_id=sicbo-table", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("road status = %d body=%s", rec.Code, rec.Body.String())
	}
	road := decodeData(t, rec)
	points, _ := road["points"].([]any)
	if road["game"] != "sicbo" || len(points) != 1 {
		t.Fatalf("unexpected road: %v", road)
	}
	point := points[0].(map[string]any)
	if point["round_id"] != roundID || point["sum"] != float64(18) || point["triple"] != true || point["winner"] != "big" {
		t.Fatalf("unexpected road point: %v", point)
	}
}

func TestSicBoCurrentRoundFindsDueRoundBeyondTenantRecentWindow(t *testing.T) {
	env := newSicBoTestEnv(t)
	token, userID := env.registerAndLogin(t, "sicbo_busy_tenant", "Str0ng!Passw0rd")
	env.fundWallet(t, "t1", userID, "CNY", 10000)
	roundID := env.seedDueSicBoRound(t, userID, "busy-tenant", 1, time.Now().UTC().Add(-time.Minute))
	seedOtherTableDraws(t, env, 201)

	handler := &sicBoHandler{draws: env.draws}
	active, err := handler.activeDraw(env.ctx, "t1", "sicbo-table")
	if err != nil || active.ID != roundID {
		t.Fatalf("active draw beyond tenant window = %+v, %v; want %q", active, err, roundID)
	}

	rec := env.request(t, http.MethodGet, "/v1/sicbo/rounds/current?table_id=sicbo-table", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("current status = %d body=%s", rec.Code, rec.Body.String())
	}
	current := decodeData(t, rec)
	if current["id"] == roundID || current["round_status"] != "open" || current["status"] != "betting_open" {
		t.Fatalf("current round did not settle and advance: %v", current)
	}
	settled, err := env.draws.GetDraw(env.ctx, "t1", roundID)
	if err != nil || settled.Status != draw.StatusSettled {
		t.Fatalf("due draw = %+v, %v; want settled", settled, err)
	}
	if available, frozen := walletBuckets(t, env.testEnv, token, "CNY"); available != 11000 || frozen != 0 {
		t.Fatalf("after settlement available/frozen = %v/%v, want 11000/0", available, frozen)
	}
}

func TestSicBoRoadFindsTableResultsBeyondTenantRecentWindow(t *testing.T) {
	env := newSicBoTestEnv(t)
	token, userID := env.registerAndLogin(t, "sicbo_busy_road", "Str0ng!Passw0rd")
	env.fundWallet(t, "t1", userID, "CNY", 10000)
	roundID := env.seedDueSicBoRound(t, userID, "busy-road", 1, time.Now().UTC().Add(-time.Minute))
	seedOtherTableDraws(t, env, 201)

	rec := env.request(t, http.MethodGet, "/v1/sicbo/road?table_id=sicbo-table&limit=10", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("road status = %d body=%s", rec.Code, rec.Body.String())
	}
	road := decodeData(t, rec)
	points, _ := road["points"].([]any)
	if road["game"] != "sicbo" || len(points) != 1 {
		t.Fatalf("road lost table result beyond tenant window: %v", road)
	}
	point := points[0].(map[string]any)
	if point["round_id"] != roundID || point["sum"] != float64(11) {
		t.Fatalf("unexpected road point: %v", point)
	}
}

func seedOtherTableDraws(t *testing.T, env sicBoTestEnv, count int) {
	t.Helper()
	if _, err := env.gamePool.Exec(env.ctx, `
		INSERT INTO game_tables
			(id, tenant_id, game_id, currency, min_bet_minor, max_bet_minor, status, odds_config)
		VALUES ('other-sicbo-table', 't1', 'sicbo', 'CNY', 100, 1000000, 1, '{}'::jsonb)
		ON CONFLICT (id) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, err := env.gamePool.Exec(env.ctx, `
		INSERT INTO draws
			(id, tenant_id, game_id, table_id, period_no, round_no, status, commitment,
			 betting_opens_at, betting_closes_at, draw_at, revealed_at)
		SELECT 'other-draw-' || n, 't1', 'sicbo', 'other-sicbo-table', n, n, 'settled', repeat('a', 64),
		       now() - interval '3 minutes', now() - interval '2 minutes', now() - interval '1 minute', now()
		FROM generate_series(1, $1::int) AS n`, count); err != nil {
		t.Fatal(err)
	}
}

func TestSicBoRoutesRequireAuthentication(t *testing.T) {
	env := newSicBoTestEnv(t)
	cases := []struct{ method, path string }{
		{http.MethodPost, "/v1/sicbo/rounds"},
		{http.MethodGet, "/v1/sicbo/rounds/current?table_id=sicbo-table"},
		{http.MethodPost, "/v1/sicbo/bets"},
		{http.MethodGet, "/v1/sicbo/results/round-1"},
		{http.MethodGet, "/v1/sicbo/road?table_id=sicbo-table"},
		{http.MethodPost, "/v1/admin/draws/round-1/vault-preview?tenant_id=t1"},
	}
	for _, tc := range cases {
		rec := env.request(t, tc.method, tc.path, nil, "", nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s status = %d, want 401; body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

func assertNoSicBoResult(t *testing.T, value map[string]any) {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal sic-bo response: %v", err)
	}
	for _, forbidden := range []string{`"result"`, `"draw"`, `"dice"`, `"outcome"`, `"server_seed"`, `"nonce"`} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("pre-close response leaked %q: %s", forbidden, encoded)
		}
	}
}
