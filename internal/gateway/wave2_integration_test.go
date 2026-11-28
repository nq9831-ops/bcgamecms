package gateway

import (
	"bytes"
	"context"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"bcgame/internal/auth"
	"bcgame/internal/compliance"
	"bcgame/internal/cryptox"
	"bcgame/internal/risk"
	"bcgame/internal/twofa"
)

func TestLobbyCatalogContract(t *testing.T) {
	env := newTestEnv(t, testConfig())
	for _, tc := range []struct {
		path string
		key  string
	}{
		{"/v1/banners", "link"},
		{"/v1/categories", "sort"},
		{"/v1/games/recent", "status"},
	} {
		rec := env.request(t, http.MethodGet, tc.path, nil, "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.path, rec.Code, rec.Body.String())
		}
		items := decodeDataList(t, rec)
		if len(items) == 0 {
			t.Fatalf("%s returned an empty catalog", tc.path)
		}
		if _, ok := items[0].(map[string]any)[tc.key]; !ok {
			t.Fatalf("%s item is missing %s: %v", tc.path, tc.key, items[0])
		}
	}
	rec := env.request(t, http.MethodGet, "/v1/games?limit=3", nil, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("games: %d %s", rec.Code, rec.Body.String())
	}
	games := decodeDataList(t, rec)
	if len(games) != 3 {
		t.Fatalf("unexpected games: %v", games)
	}
	first := games[0].(map[string]any)
	if first["id"] != "speed-baccarat" || first["status"] != "ONLINE" || first["is_hot"] != true || first["is_new"] != false {
		t.Fatalf("game does not match H5 WireGame: %v", first)
	}
	cursor, _ := decodeMeta(t, rec)["next_cursor"].(string)
	if cursor == "" || decodeMeta(t, rec)["has_more"] != true {
		t.Fatalf("missing cursor: %v", decodeMeta(t, rec))
	}
	rec = env.request(t, http.MethodGet, "/v1/games?category_id=cat-slot&search=", nil, "", nil)
	filtered := decodeDataList(t, rec)
	if len(filtered) != 2 {
		t.Fatalf("slot games = %d, want 2", len(filtered))
	}
	rec = env.request(t, http.MethodGet, "/v1/games/not-found", nil, "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing game = %d", rec.Code)
	}
	rec = env.request(t, http.MethodGet, "/v1/games?cursor=bad", nil, "", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid cursor = %d", rec.Code)
	}
}

func TestHistoryPaymentAndPayeeContracts(t *testing.T) {
	env := newTestEnv(t, testConfig())
	token, userID := env.registerAndLogin(t, "payuser", "Str0ng!Passw0rd")
	rec := env.request(t, http.MethodPost, "/v1/deposits", map[string]any{
		"channel_id": "bank_cn_01", "currency": "CNY", "amount_minor": 5000,
	}, token, map[string]string{"Idempotency-Key": "history-deposit"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("deposit: %d %s", rec.Code, rec.Body.String())
	}
	orderID := decodeData(t, rec)["order_id"].(string)
	rec = env.request(t, http.MethodGet, "/v1/deposits?status=PENDING", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("deposits: %d %s", rec.Code, rec.Body.String())
	}
	deposits := decodeDataList(t, rec)
	if len(deposits) != 1 {
		t.Fatalf("deposits = %v", deposits)
	}
	deposit := deposits[0].(map[string]any)
	if deposit["order_id"] != orderID || deposit["id"] != orderID || deposit["status"] != "PENDING" {
		t.Fatalf("deposit does not match H5 WireGatewayDepositOrder: %v", deposit)
	}
	rec = env.request(t, http.MethodGet, "/v1/deposits/"+orderID, nil, token, nil)
	if rec.Code != http.StatusOK || decodeData(t, rec)["order_id"] != orderID {
		t.Fatalf("deposit detail: %d %s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodGet, "/v1/payment/channels", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("channels: %d %s", rec.Code, rec.Body.String())
	}
	channels := decodeDataList(t, rec)
	if len(channels) != 1 {
		t.Fatalf("channels = %v", channels)
	}
	channel := channels[0].(map[string]any)
	if channel["method"] != "BANK" || channel["fee_bps"] != float64(0) || channel["eta_minutes"] != float64(0) {
		t.Fatalf("channel does not match H5 WireDepositChannel: %v", channel)
	}
	assertWireMoney(t, channel["min"], 100, "CNY")
	assertWireMoney(t, channel["max"], 100000000, "CNY")
	other, _ := env.registerAndLogin(t, "otherpay", "Str0ng!Passw0rd")
	rec = env.request(t, http.MethodGet, "/v1/deposits/"+orderID, nil, other, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("foreign deposit = %d", rec.Code)
	}

	rec = env.request(t, http.MethodPost, "/v1/payees", map[string]any{
		"name": "Alice", "account_no": "6222000012345678", "method": "bank",
	}, token, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create payee: %d %s", rec.Code, rec.Body.String())
	}
	payeeID := decodeData(t, rec)["id"].(string)
	if strings.Contains(rec.Body.String(), "6222000012345678") {
		t.Fatal("payee response leaked account number")
	}
	for _, path := range []string{"/v1/payees", "/v1/payment/withdraw-methods"} {
		rec = env.request(t, http.MethodGet, path, nil, token, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
		items := decodeDataList(t, rec)
		if len(items) != 1 || items[0].(map[string]any)["id"] != payeeID {
			t.Fatalf("%s = %v", path, items)
		}
	}
	rec = env.request(t, http.MethodGet, "/v1/payment/withdraw-methods", nil, token, nil)
	method := decodeDataList(t, rec)[0].(map[string]any)
	for _, key := range []string{"min", "max", "fee"} {
		assertWireMoney(t, method[key], 0, "CNY")
	}
	if method["eta_minutes"] != float64(0) {
		t.Fatalf("withdraw method does not match H5 WireWithdrawMethod: %v", method)
	}
	rec = env.request(t, http.MethodDelete, "/v1/payees/"+payeeID, nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete payee: %d %s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodDelete, "/v1/payees/"+payeeID, nil, token, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("repeat delete = %d", rec.Code)
	}

	rec = env.request(t, http.MethodPost, "/v1/deposits/callback", map[string]any{
		"tenant_id": "t1", "channel_id": "bank_cn_01", "channel_order_id": "history-paid",
		"order_id": orderID, "event_type": "paid", "amount_minor": 5000,
	}, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("credit deposit: %d %s", rec.Code, rec.Body.String())
	}
	var walletID int64
	if err := env.ledgerPool.QueryRow(env.ctx, `SELECT id FROM ledger_accounts WHERE tenant_id='t1' AND user_id=$1`, userID).Scan(&walletID); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{fmt.Sprintf("/v1/wallets/%d/transactions", walletID), "/v1/wallets/wallet-cny/transactions"} {
		rec = env.request(t, http.MethodGet, path, nil, token, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
		transactions := decodeDataList(t, rec)
		if len(transactions) != 1 {
			t.Fatalf("%s transactions = %v", path, transactions)
		}
		tx := transactions[0].(map[string]any)
		id, ok := tx["id"].(string)
		if !ok || id == "" || tx["type"] != "DEPOSIT" || tx["status"] != "SUCCESS" || tx["memo"] == nil {
			t.Fatalf("transaction does not match H5 WireTx: %v", tx)
		}
		assertWireMoney(t, tx["amount"], 5000, "CNY")
		assertWireMoney(t, tx["balance_after"], 5000, "CNY")
		if _, err := time.Parse(time.RFC3339, tx["created_at"].(string)); err != nil {
			t.Fatalf("transaction created_at is not RFC3339: %v", tx["created_at"])
		}
	}
	rec = env.request(t, http.MethodGet, "/v1/wallets/wallet-cny/transactions?type=DEPOSIT&limit=1", nil, token, nil)
	if rec.Code != http.StatusOK || len(decodeDataList(t, rec)) != 1 || decodeMeta(t, rec)["has_more"] != false {
		t.Fatalf("filtered alias transactions: %d %s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodGet, "/v1/wallets/999999/transactions", nil, token, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("foreign wallet = %d", rec.Code)
	}
	rec = env.request(t, http.MethodGet, "/v1/wallets/wallet-usd/transactions", nil, token, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown wallet alias = %d", rec.Code)
	}
}

func TestTableAndBetListContracts(t *testing.T) {
	env := newTestEnv(t, testConfig())
	token, userID := env.registerAndLogin(t, "betlist", "Str0ng!Passw0rd")
	env.seedRound(t, "round-list", "table-list", 2)
	rec := env.request(t, http.MethodGet, "/v1/tables/table-list", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("table: %d %s", rec.Code, rec.Body.String())
	}
	if table := decodeData(t, rec); table["min_bet_minor"] != float64(100) || table["odds_config"] == nil {
		t.Fatalf("unexpected table: %v", table)
	}
	rec = env.request(t, http.MethodGet, "/v1/tables/missing", nil, token, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing table = %d", rec.Code)
	}
	env.fundWallet(t, "t1", userID, "CNY", 10000)
	rec = env.request(t, http.MethodPost, "/v1/bets", map[string]any{
		"round_id": "round-list", "game_id": "game-1", "table_id": "table-list",
		"bet_type": "main.player", "selection": "player", "amount_minor": 100, "currency": "CNY", "odds": "2.00",
	}, token, map[string]string{"Idempotency-Key": "list-bet"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("bet: %d %s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodGet, "/v1/bets?status=ACCEPTED&created_from=2000-01-01T00:00:00Z", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list bets: %d %s", rec.Code, rec.Body.String())
	}
	bets := decodeData(t, rec)["bets"].([]any)
	if len(bets) != 1 {
		t.Fatalf("bets = %v", bets)
	}
	rec = env.request(t, http.MethodGet, "/v1/bets?created_from=bad", nil, token, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad created_from = %d", rec.Code)
	}
}

func TestPromotionListAndClaimContract(t *testing.T) {
	env := newTestEnv(t, testConfig())
	token, _ := env.registerAndLogin(t, "promouser", "Str0ng!Passw0rd")
	now := time.Now().UTC()
	rules := `{"trigger":{"min_amount_minor":1},"reward":{"calc":"fixed","fixed_minor":100,"max_reward_minor":100},"constraint":{"turnover_multiple":1,"expire_seconds":3600}}`
	if _, err := env.promoPool.Exec(env.ctx, `
		INSERT INTO promo_campaigns (id,tenant_id,code,type,status,rules,per_user_limit,start_at,end_at)
		VALUES ('active','t1','active',2,3,$1,1,$2,$3),('draft','t1','draft',2,1,$1,1,$2,$3),('expired','t1','expired',2,3,$1,1,$4,$2)`,
		rules, now.Add(-time.Hour), now.Add(time.Hour), now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	rec := env.request(t, http.MethodGet, "/v1/promotions", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("promotions: %d %s", rec.Code, rec.Body.String())
	}
	items := decodeDataList(t, rec)
	if len(items) != 1 || items[0].(map[string]any)["id"] != "active" {
		t.Fatalf("promotions = %v", items)
	}
	promo := items[0].(map[string]any)
	if promo["title"] != "active" || promo["description"] != "" || promo["tag"] == nil ||
		promo["claimed"] != false || promo["progress"] != float64(0) || promo["required_minor"] != float64(0) ||
		promo["accrued_minor"] != float64(0) || promo["wagering_status"] != "active" {
		t.Fatalf("promotion does not match H5 WirePromo: %v", promo)
	}
	assertWireMoney(t, promo["reward"], 100, "CNY")
	if _, err := time.Parse(time.RFC3339, promo["ends_at"].(string)); err != nil {
		t.Fatalf("promotion ends_at is not RFC3339: %v", promo["ends_at"])
	}
	for id, code := range map[string]string{"draft": "PROMO_INACTIVE", "expired": "PROMO_EXPIRED"} {
		rec = env.request(t, http.MethodPost, "/v1/promotions/"+id+"/claim", nil, token, nil)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("claim %s = %d %s", id, rec.Code, rec.Body.String())
		}
		if got, _, _ := decodeError(t, rec); got != code {
			t.Fatalf("claim %s code = %s", id, got)
		}
	}
	rec = env.request(t, http.MethodPost, "/v1/promotions/active/claim", nil, token, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("claim active: %d %s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodPost, "/v1/promotions/active/claim", nil, token, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("repeat claim = %d", rec.Code)
	}
	if code, _, _ := decodeError(t, rec); code != "ALREADY_CLAIMED" {
		t.Fatalf("repeat claim code = %s", code)
	}
}

func TestAgentQueryContracts(t *testing.T) {
	env := newTestEnv(t, testConfig())
	token, agentID := env.registerAndLogin(t, "agentone", "Str0ng!Passw0rd")
	_, childID := env.registerAndLogin(t, "childone", "Str0ng!Passw0rd")
	if _, err := env.agentPool.Exec(env.ctx, `
		INSERT INTO agents (tenant_id,user_id,parent_id,code) VALUES ('t1',$1,NULL,'agent01'),('t1',$2,$1,'child01')`, agentID, childID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.agentPool.Exec(env.ctx, `
		INSERT INTO commission_records (id,tenant_id,agent_id,period,currency,basis,rate_bp,base_minor,amount_minor)
		VALUES ('c1','t1',$1,'2026-11','CNY',2,100,1000,100)`, agentID); err != nil {
		t.Fatal(err)
	}
	rec := env.request(t, http.MethodGet, "/v1/agent/summary", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("agent summary: %d %s", rec.Code, rec.Body.String())
	}
	summary := decodeData(t, rec)
	if summary["code"] != "agent01" || summary["level"] != float64(1) || summary["downline_count"] != float64(1) {
		t.Fatalf("summary does not match H5 WireAgentSummary: %v", summary)
	}
	assertWireMoney(t, summary["commission"], 100, "CNY")
	assertWireMoney(t, summary["month_bet"], 1000, "CNY")
	assertWireMoney(t, summary["month_commission"], 100, "CNY")

	rec = env.request(t, http.MethodGet, "/v1/agent/subordinates", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("agent subordinates: %d %s", rec.Code, rec.Body.String())
	}
	downlines := decodeDataList(t, rec)
	if len(downlines) != 1 {
		t.Fatalf("downlines = %v", downlines)
	}
	downline := downlines[0].(map[string]any)
	if downline["id"] != childID || downline["nickname"] != "childone" || downline["level"] != float64(1) {
		t.Fatalf("downline does not match H5 WireDownline: %v", downline)
	}
	assertWireMoney(t, downline["month_bet"], 0, "CNY")
	assertWireMoney(t, downline["month_commission"], 0, "CNY")
	if _, err := time.Parse(time.RFC3339, downline["joined_at"].(string)); err != nil {
		t.Fatalf("downline joined_at is not RFC3339: %v", downline["joined_at"])
	}

	rec = env.request(t, http.MethodGet, "/v1/agent/commissions?days=30", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("agent commissions: %d %s", rec.Code, rec.Body.String())
	}
	reports := decodeDataList(t, rec)
	if len(reports) != 1 {
		t.Fatalf("reports = %v", reports)
	}
	report := reports[0].(map[string]any)
	if report["date"] != "2026-11" || report["bet_count"] != float64(0) {
		t.Fatalf("report does not match H5 WireAgentReport: %v", report)
	}
	assertWireMoney(t, report["bet"], 1000, "CNY")
	assertWireMoney(t, report["commission"], 100, "CNY")
	rec = env.request(t, http.MethodGet, "/v1/agent/commissions?days=0", nil, token, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid days = %d", rec.Code)
	}
	nonAgent, _ := env.registerAndLogin(t, "normalone", "Str0ng!Passw0rd")
	rec = env.request(t, http.MethodGet, "/v1/agent/summary", nil, nonAgent, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("non-agent = %d", rec.Code)
	}
	if code, _, _ := decodeError(t, rec); code != "NOT_AGENT" {
		t.Fatalf("non-agent code = %s", code)
	}
}

func TestMeExtensionsContract(t *testing.T) {
	env := newTestEnv(t, testConfig())
	keys := useAccountSecurity(t, env, "")
	token, userID := env.registerAndLogin(t, "meuser", "Str0ng!Passw0rd")
	if err := env.opts.Auth.SetContact(env.ctx, userID, "+8613800138000", "alice@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.vipPool.Exec(env.ctx, `
		INSERT INTO vip_tiers (tenant_id,level,name,min_turnover_minor,rebate_bp) VALUES ('t1',2,'Gold',0,0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := env.vipPool.Exec(env.ctx, `
		INSERT INTO vip_members (tenant_id,user_id,level,turnover_minor,currency) VALUES ('t1',$1,2,0,'CNY')`, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.agentPool.Exec(env.ctx, `INSERT INTO agents (tenant_id,user_id,code) VALUES ('t1',$1,'meagent')`, userID); err != nil {
		t.Fatal(err)
	}
	rec := env.request(t, http.MethodGet, "/v1/me", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("me: %d %s", rec.Code, rec.Body.String())
	}
	me := decodeData(t, rec)
	if me["phone_masked"] != "+86*********00" || me["email_masked"] != "a***@example.com" {
		t.Fatalf("masked contact = %v", me)
	}
	vip, _ := me["vip_detail"].(map[string]any)
	agent, _ := me["agent"].(map[string]any)
	if me["vip"] != float64(2) || me["vip_level"] != float64(2) || vip["level"] != float64(2) ||
		vip["name"] != "Gold" || agent["code"] != "meagent" {
		t.Fatalf("me extensions = %v", me)
	}
	if keys == nil {
		t.Fatal("missing test keyring")
	}
}

func TestLoginTOTPBranches(t *testing.T) {
	env := newTestEnv(t, testConfig())
	useAccountSecurity(t, env, "")
	token, userID := env.registerAndLogin(t, "totpuser", "Str0ng!Passw0rd")
	rec := env.request(t, http.MethodPost, "/v1/auth/2fa/enroll", nil, token, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("enroll: %d %s", rec.Code, rec.Body.String())
	}
	secret := decodeData(t, rec)["secret"].(string)
	code, err := twofa.GenerateCode(secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	rec = env.request(t, http.MethodPost, "/v1/auth/2fa/activate", map[string]any{"code": code}, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("activate: %d %s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodGet, "/v1/auth/2fa", nil, token, nil)
	if decodeData(t, rec)["enabled"] != true {
		t.Fatalf("2fa status: %s", rec.Body.String())
	}
	login := func(otp string) *httptest.ResponseRecorder {
		body := map[string]any{"username": "totpuser", "password": "Str0ng!Passw0rd"}
		if otp != "" {
			body["otp_code"] = otp
		}
		return env.request(t, http.MethodPost, "/v1/auth/login", body, "", nil)
	}
	rec = login("")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing otp = %d %s", rec.Code, rec.Body.String())
	}
	if code, _, _ := decodeError(t, rec); code != "TOTP_REQUIRED" {
		t.Fatalf("missing otp code = %s", code)
	}
	rec = login("000000")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong otp = %d %s", rec.Code, rec.Body.String())
	}
	if code, _, _ := decodeError(t, rec); code != "INVALID_CODE" {
		t.Fatalf("wrong otp code = %s", code)
	}
	if _, err := env.authPool.Exec(env.ctx, `UPDATE user_2fa SET last_used_step=last_used_step-1 WHERE user_id=$1`, userID); err != nil {
		t.Fatal(err)
	}
	code, _ = twofa.GenerateCode(secret, time.Now())
	rec = login(code)
	if rec.Code != http.StatusOK || decodeData(t, rec)["access_token"] == "" {
		t.Fatalf("valid otp = %d %s", rec.Code, rec.Body.String())
	}
	token = decodeData(t, rec)["access_token"].(string)
	if _, err := env.authPool.Exec(env.ctx, `UPDATE user_2fa SET last_used_step=last_used_step-1 WHERE user_id=$1`, userID); err != nil {
		t.Fatal(err)
	}
	code, _ = twofa.GenerateCode(secret, time.Now())
	rec = env.request(t, http.MethodPost, "/v1/auth/2fa/disable", map[string]any{"code": code}, token, nil)
	if rec.Code != http.StatusOK || decodeData(t, rec)["enabled"] != false {
		t.Fatalf("disable 2fa = %d %s", rec.Code, rec.Body.String())
	}
}

func TestKYCLimitsAndSubmissionContract(t *testing.T) {
	env := newTestEnv(t, testConfig())
	token, userID := env.registerAndLogin(t, "kycuser", "Str0ng!Passw0rd")
	rec := env.request(t, http.MethodGet, "/v1/kyc", nil, token, nil)
	if rec.Code != http.StatusOK || decodeData(t, rec)["status"] != "NONE" {
		t.Fatalf("initial kyc: %d %s", rec.Code, rec.Body.String())
	}
	rec = uploadKYC(t, env, token, "front", "image/jpeg", []byte("jpeg"))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured upload = %d %s", rec.Code, rec.Body.String())
	}
	if code, _, _ := decodeError(t, rec); code != "KYC_UPLOAD_UNAVAILABLE" {
		t.Fatalf("unconfigured code = %s", code)
	}
	useAccountSecurity(t, env, t.TempDir())
	rec = uploadKYC(t, env, token, "front", "image/jpeg", []byte("jpeg"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body.String())
	}
	fileID := decodeData(t, rec)["file_id"].(string)
	rec = uploadKYC(t, env, token, "front", "text/plain", []byte("plain"))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid mime = %d %s", rec.Code, rec.Body.String())
	}
	rec = uploadKYC(t, env, token, "front", "image/jpeg", bytes.Repeat([]byte("x"), (5<<20)+1))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("large file = %d %s", rec.Code, rec.Body.String())
	}
	rec = uploadKYC(t, env, token, "front", "image/jpeg", bytes.Repeat([]byte("x"), maxKYCUploadBytes))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized multipart = %d %s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodPost, "/v1/kyc", map[string]any{
		"level": 1, "doc_type": "ID_CARD", "doc_no": "ID-123456", "name": "Alice", "front_file_id": fileID,
	}, token, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("submit kyc: %d %s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodGet, "/v1/kyc", nil, token, nil)
	if rec.Code != http.StatusOK || decodeData(t, rec)["status"] != "PENDING" {
		t.Fatalf("get kyc: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := env.authPool.Exec(env.ctx, `UPDATE kyc_records SET status=3,reject_code='DOC_MISMATCH' WHERE user_id=$1`, userID); err != nil {
		t.Fatal(err)
	}
	rec = env.request(t, http.MethodGet, "/v1/kyc", nil, token, nil)
	if rejected := decodeData(t, rec); rejected["status"] != "REJECTED" || rejected["rejection_reason"] != "DOC_MISMATCH" {
		t.Fatalf("rejected kyc: %v", rejected)
	}
	if _, err := env.authPool.Exec(env.ctx, `UPDATE kyc_records SET status=2 WHERE user_id=$1`, userID); err != nil {
		t.Fatal(err)
	}
	rec = env.request(t, http.MethodGet, "/v1/kyc", nil, token, nil)
	if decodeData(t, rec)["status"] != "VERIFIED" {
		t.Fatalf("verified kyc: %s", rec.Body.String())
	}

	aliasToken, _ := env.registerAndLogin(t, "kycalias", "Str0ng!Passw0rd")
	rec = env.request(t, http.MethodPost, "/v1/kyc", map[string]any{
		"level": 1, "document_type": "id_card", "document_number": "ID-987654", "name": "Bob",
	}, aliasToken, nil)
	if rec.Code != http.StatusCreated || decodeData(t, rec)["status"] != "PENDING" {
		t.Fatalf("submit H5 kyc aliases: %d %s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodGet, "/v1/kyc", nil, aliasToken, nil)
	if decodeData(t, rec)["status"] != "PENDING" {
		t.Fatalf("get alias kyc: %s", rec.Body.String())
	}
}

func TestWithdrawalComplianceMapping(t *testing.T) {
	cases := []struct {
		name   string
		cfg    compliance.Config
		risk   risk.Action
		seed   string
		status int
		code   string
	}{
		{"kyc", compliance.Config{MinKYCLevel: 1}, risk.Allow, "", http.StatusUnprocessableEntity, "KYC_REQUIRED"},
		{"totp", compliance.Config{Require2FA: true}, risk.Allow, "", http.StatusUnprocessableEntity, "TOTP_REQUIRED"},
		{"wagering", compliance.Config{}, risk.Allow, "wagering", http.StatusUnprocessableEntity, "WAGERING_UNFULFILLED"},
		{"limit", compliance.Config{MaxPerTxMinor: 100}, risk.Allow, "", http.StatusUnprocessableEntity, "LIMIT_EXCEEDED"},
		{"frequency", compliance.Config{MaxPerWindow: 1}, risk.Allow, "existing", http.StatusTooManyRequests, "TOO_FREQUENT"},
		{"risk denied", compliance.Config{}, risk.Deny, "", http.StatusForbidden, "RISK_DENIED"},
		{"risk review", compliance.Config{}, risk.Review, "", http.StatusForbidden, "RISK_REVIEW"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t, testConfig())
			token, userID := env.registerAndLogin(t, "compliance", "Str0ng!Passw0rd")
			env.fundWallet(t, "t1", userID, "CNY", 100000)
			env.seedPayee(t, userID)
			if tc.seed == "existing" {
				if _, err := env.withdrawPool.Exec(env.ctx, `
					INSERT INTO withdrawal_orders (id,tenant_id,user_id,payee_id,amount_minor,fee_minor,currency,status,idempotency_key)
					VALUES ('existing','t1',$1,'payee-1',1,0,'CNY',1,'existing')`, userID); err != nil {
					t.Fatal(err)
				}
			}
			if tc.seed == "wagering" {
				if _, err := env.promoPool.Exec(env.ctx, `
					INSERT INTO promo_campaigns (id,tenant_id,code,type,status,rules,start_at,end_at)
					VALUES ('wc','t1','wc',2,3,'{}',now()-interval '1 hour',now()+interval '1 hour')`); err != nil {
					t.Fatal(err)
				}
				if _, err := env.promoPool.Exec(env.ctx, `
					INSERT INTO promo_grants (id,tenant_id,user_id,campaign_id,reward_minor,currency,status,idempotency_key,journal_no,expire_at,issued_at)
					VALUES ('wg','t1',$1,'wc',100,'CNY',2,'wg','wg',now()+interval '1 hour',now())`, userID); err != nil {
					t.Fatal(err)
				}
				if _, err := env.promoPool.Exec(env.ctx, `INSERT INTO promo_wagering (grant_id,required_minor,status) VALUES ('wg',100,1)`); err != nil {
					t.Fatal(err)
				}
			}
			env.opts.Compliance = compliance.NewService(env.withdrawPool, tc.cfg, compliance.Sources{
				KYC: env.opts.Auth, TwoFA: env.opts.AuthStore, Wagering: env.opts.Promo, Risk: fixedRisk(tc.risk),
			})
			server, err := NewServer(env.opts)
			if err != nil {
				t.Fatal(err)
			}
			env.server = server
			rec := env.request(t, http.MethodPost, "/v1/withdrawals", map[string]any{
				"payee_id": "payee-1", "currency": "CNY", "amount_minor": 1000, "fee_minor": 0,
			}, token, map[string]string{"Idempotency-Key": "compliance-key"})
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.status, rec.Body.String())
			}
			if code, _, _ := decodeError(t, rec); code != tc.code {
				t.Fatalf("code = %s, want %s", code, tc.code)
			}
		})
	}
}

func useAccountSecurity(t *testing.T, env *testEnv, filesDir string) *cryptox.Keyring {
	t.Helper()
	key := bytes.Repeat([]byte{0x42}, 32)
	keys, err := cryptox.New("v1", map[string][]byte{"v1": key})
	if err != nil {
		t.Fatal(err)
	}
	store := auth.NewStore(env.authPool)
	if filesDir != "" {
		store, err = auth.NewStoreWithFiles(env.authPool, filesDir)
		if err != nil {
			t.Fatal(err)
		}
	}
	store = store.WithKeyring(keys)
	env.opts.AuthStore = store
	env.opts.Auth = auth.NewServiceWithKeyring(store, keys)
	env.opts.Compliance = compliance.NewService(env.withdrawPool, compliance.Config{}, compliance.Sources{
		KYC: env.opts.Auth, TwoFA: store, Wagering: env.opts.Promo,
	})
	server, err := NewServer(env.opts)
	if err != nil {
		t.Fatal(err)
	}
	env.server = server
	return keys
}

func uploadKYC(t *testing.T, env *testEnv, token, kind, mimeType string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	_ = writer.WriteField("kind", kind)
	part, err := writer.CreatePart(textproto.MIMEHeader{
		"Content-Type":        {mimeType},
		"Content-Disposition": {`form-data; name="file"; filename="document.jpg"`},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return env.requestWithReader(t, http.MethodPost, "/v1/kyc/files", &body, token,
		map[string]string{"Content-Type": writer.FormDataContentType()})
}

type fixedRisk risk.Action

func (f fixedRisk) Evaluate(context.Context, risk.Request) (risk.Decision, error) {
	return risk.Decision{Action: risk.Action(f)}, nil
}
