package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"bcgame/internal/api"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestFullChainAuthBetBalance(t *testing.T) {
	env := newTestEnv(t, testConfig())
	token, userID := env.registerAndLogin(t, "alice", "Str0ng!Passw0rd")

	rec := env.request(t, http.MethodGet, "/v1/me", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("/v1/me status = %d body=%s", rec.Code, rec.Body.String())
	}
	me := decodeData(t, rec)
	if me["id"] != userID || me["tenant_id"] != "t1" || me["username"] != "alice" {
		t.Fatalf("unexpected /v1/me payload: %v", me)
	}

	env.fundWallet(t, "t1", userID, "CNY", 100000)
	if balance := walletAvailable(t, env, token, "CNY"); balance != 100000 {
		t.Fatalf("seeded available = %v", balance)
	}

	env.seedRound(t, "round-1", "table-1", 2)

	rec = env.request(t, http.MethodGet, "/v1/tables/table-1/rounds/current", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("current round status = %d body=%s", rec.Code, rec.Body.String())
	}
	if round := decodeData(t, rec); round["id"] != "round-1" || round["status_text"] != "OPEN" {
		t.Fatalf("unexpected round: %v", round)
	}

	rec = env.request(t, http.MethodGet, "/v1/tables/table-1/rounds?limit=10", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("rounds list status = %d body=%s", rec.Code, rec.Body.String())
	}
	rounds := decodeDataList(t, rec)
	if len(rounds) != 1 {
		t.Fatalf("rounds list = %v", rounds)
	}
	if meta := decodeMeta(t, rec); meta["has_more"] != false {
		t.Fatalf("unexpected pagination meta: %v", meta)
	}

	betBody := map[string]any{
		"round_id": "round-1", "game_id": "game-1", "table_id": "table-1",
		"bet_type": "main.player", "selection": "player",
		"amount_minor": 10000, "currency": "CNY", "odds": "1.95",
	}
	rec = env.request(t, http.MethodPost, "/v1/bets", betBody, token, map[string]string{"Idempotency-Key": "bet-key-1"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("place bet status = %d body=%s", rec.Code, rec.Body.String())
	}
	betData := decodeData(t, rec)
	betID, _ := betData["bet_id"].(string)
	if betID == "" || betData["status"] != "ACCEPTED" {
		t.Fatalf("unexpected bet payload: %v", betData)
	}
	stake, _ := betData["total_stake"].(map[string]any)
	if stake["amount_minor"] != float64(10000) || stake["currency"] != "CNY" {
		t.Fatalf("unexpected stake: %v", stake)
	}

	rec = env.request(t, http.MethodPost, "/v1/bets", betBody, token, map[string]string{"Idempotency-Key": "bet-key-1"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("idempotent replay status = %d body=%s", rec.Code, rec.Body.String())
	}
	if replayID := decodeData(t, rec)["bet_id"]; replayID != betID {
		t.Fatalf("replay bet id = %v, want %v", replayID, betID)
	}
	if available, frozen := walletBuckets(t, env, token, "CNY"); available != 90000 || frozen != 10000 {
		t.Fatalf("after bet available=%v frozen=%v", available, frozen)
	}

	rec = env.request(t, http.MethodGet, "/v1/bets/"+betID, nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get bet status = %d body=%s", rec.Code, rec.Body.String())
	}
	if bet := decodeData(t, rec); bet["status"] != "PENDING" || bet["status_code"] != float64(2) || bet["settled"] != false {
		t.Fatalf("unexpected bet: %v", bet)
	}

	rec = env.request(t, http.MethodGet, "/v1/bets/"+betID+"/settlement", nil, token, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("settlement before settle status = %d body=%s", rec.Code, rec.Body.String())
	}

	if err := env.game.SettleBet(env.ctx, env.ledger, "t1", betID, true, 19500); err != nil {
		t.Fatalf("settle bet: %v", err)
	}

	rec = env.request(t, http.MethodGet, "/v1/bets/"+betID+"/settlement", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("settlement status = %d body=%s", rec.Code, rec.Body.String())
	}
	settlement := decodeData(t, rec)
	payout, _ := settlement["payout"].(map[string]any)
	if settlement["win"] != true || settlement["settled"] != true || payout["amount_minor"] != float64(19500) {
		t.Fatalf("unexpected settlement: %v", settlement)
	}

	if available, frozen := walletBuckets(t, env, token, "CNY"); available != 109500 || frozen != 0 {
		t.Fatalf("after settle available=%v frozen=%v", available, frozen)
	}
}

func TestDepositOrderAndCallback(t *testing.T) {
	env := newTestEnv(t, testConfig())
	token, _ := env.registerAndLogin(t, "dave", "Str0ng!Passw0rd")

	rec := env.request(t, http.MethodPost, "/v1/deposits", map[string]any{
		"channel_id": "bank_cn_01", "currency": "CNY", "amount_minor": 50000,
	}, token, map[string]string{"Idempotency-Key": "dep-key-1"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create deposit status = %d body=%s", rec.Code, rec.Body.String())
	}
	orderID, _ := decodeData(t, rec)["order_id"].(string)
	if orderID == "" {
		t.Fatalf("no order id: %s", rec.Body.String())
	}

	rec = env.request(t, http.MethodPost, "/v1/deposits", map[string]any{
		"channel_id": "bank_cn_01", "currency": "CNY", "amount_minor": 50000,
	}, token, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing idempotency status = %d body=%s", rec.Code, rec.Body.String())
	}

	rec = env.request(t, http.MethodPost, "/v1/deposits/callback", map[string]any{
		"tenant_id": "t1", "channel_id": "bank_cn_01", "channel_order_id": "chan-1",
		"order_id": orderID, "event_type": "paid", "amount_minor": 50000,
	}, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("callback status = %d body=%s", rec.Code, rec.Body.String())
	}
	if balance := walletAvailable(t, env, token, "CNY"); balance != 50000 {
		t.Fatalf("available after callback = %v", balance)
	}
}

func TestWithdrawCreateAndQuery(t *testing.T) {
	env := newTestEnv(t, testConfig())
	token, userID := env.registerAndLogin(t, "erin", "Str0ng!Passw0rd")
	env.fundWallet(t, "t1", userID, "CNY", 100000)
	env.seedPayee(t, userID)

	rec := env.request(t, http.MethodPost, "/v1/withdrawals", map[string]any{
		"payee_id": "payee-1", "method_id": "wm-bank-cny", "currency": "CNY", "amount_minor": 30000,
	}, token, map[string]string{"Idempotency-Key": "wd-key-1"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create withdrawal status = %d body=%s", rec.Code, rec.Body.String())
	}
	orderID, _ := decodeData(t, rec)["order_id"].(string)
	if orderID == "" {
		t.Fatalf("no order id: %s", rec.Body.String())
	}

	rec = env.request(t, http.MethodGet, "/v1/withdrawals?status=PENDING&limit=10", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list withdrawals status = %d body=%s", rec.Code, rec.Body.String())
	}
	withdrawals := decodeDataList(t, rec)
	if len(withdrawals) != 1 {
		t.Fatalf("unexpected withdrawals: %v", withdrawals)
	}
	withdrawal := withdrawals[0].(map[string]any)
	if withdrawal["order_id"] != orderID || withdrawal["id"] != orderID || withdrawal["status"] != "PENDING" || withdrawal["payee_id"] != "payee-1" {
		t.Fatalf("withdrawal does not match H5 WireGatewayWithdrawalOrder: %v", withdrawal)
	}
	rec = env.request(t, http.MethodGet, "/v1/withdrawals?status=UNKNOWN", nil, token, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid withdrawal status = %d body=%s", rec.Code, rec.Body.String())
	}
	if code, _, _ := decodeError(t, rec); code != "VALIDATION_FAILED" {
		t.Fatalf("invalid withdrawal status code = %q", code)
	}

	rec = env.request(t, http.MethodGet, "/v1/withdrawals/"+orderID, nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get withdrawal status = %d body=%s", rec.Code, rec.Body.String())
	}
	order := decodeData(t, rec)
	if order["order_id"] != orderID || order["payee_id"] != "payee-1" || order["status"] != "PENDING" ||
		order["amount_minor"] != float64(30000) || order["fee_minor"] != float64(0) {
		t.Fatalf("unexpected withdrawal: %v", order)
	}

	otherToken, _ := env.registerAndLogin(t, "frank", "Str0ng!Passw0rd")
	rec = env.request(t, http.MethodGet, "/v1/withdrawals/"+orderID, nil, otherToken, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("cross-user withdrawal status = %d, want 404", rec.Code)
	}
}

func TestIdempotencyPayloadConflictsReturn409(t *testing.T) {
	env := newTestEnv(t, testConfig())
	token, userID := env.registerAndLogin(t, "idempotency_user", "Str0ng!Passw0rd")
	env.fundWallet(t, "t1", userID, "CNY", 100000)
	env.seedRound(t, "round-idempotency", "table-1", 2)
	env.seedPayee(t, userID)

	assertConflict := func(rec *httptest.ResponseRecorder, operation string) {
		t.Helper()
		if rec.Code != http.StatusConflict {
			t.Fatalf("%s conflict status = %d, want 409; body=%s", operation, rec.Code, rec.Body.String())
		}
		if code, _, _ := decodeError(t, rec); code != api.CodeConflict {
			t.Fatalf("%s conflict code = %q, want %q", operation, code, api.CodeConflict)
		}
	}

	bet := map[string]any{
		"round_id": "round-idempotency", "game_id": "game-1", "table_id": "table-1",
		"bet_type": "main.player", "selection": "player",
		"amount_minor": 10000, "currency": "CNY", "odds": "1.95",
	}
	rec := env.request(t, http.MethodPost, "/v1/bets", bet, token, map[string]string{"Idempotency-Key": "bet-conflict-key"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create bet status = %d body=%s", rec.Code, rec.Body.String())
	}
	betID := decodeData(t, rec)["bet_id"]
	rec = env.request(t, http.MethodPost, "/v1/bets", bet, token, map[string]string{"Idempotency-Key": "bet-conflict-key"})
	if rec.Code != http.StatusCreated || decodeData(t, rec)["bet_id"] != betID {
		t.Fatalf("bet replay status = %d body=%s", rec.Code, rec.Body.String())
	}
	bet["amount_minor"] = 10001
	rec = env.request(t, http.MethodPost, "/v1/bets", bet, token, map[string]string{"Idempotency-Key": "bet-conflict-key"})
	assertConflict(rec, "bet")

	deposit := map[string]any{"channel_id": "bank_cn_01", "currency": "CNY", "amount_minor": 50000}
	rec = env.request(t, http.MethodPost, "/v1/deposits", deposit, token, map[string]string{"Idempotency-Key": "deposit-conflict-key"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create deposit status = %d body=%s", rec.Code, rec.Body.String())
	}
	depositID := decodeData(t, rec)["order_id"]
	rec = env.request(t, http.MethodPost, "/v1/deposits", deposit, token, map[string]string{"Idempotency-Key": "deposit-conflict-key"})
	if rec.Code != http.StatusCreated || decodeData(t, rec)["order_id"] != depositID {
		t.Fatalf("deposit replay status = %d body=%s", rec.Code, rec.Body.String())
	}
	deposit["amount_minor"] = 50001
	rec = env.request(t, http.MethodPost, "/v1/deposits", deposit, token, map[string]string{"Idempotency-Key": "deposit-conflict-key"})
	assertConflict(rec, "deposit")

	withdrawal := map[string]any{"payee_id": "payee-1", "method_id": "wm-bank-cny", "currency": "CNY", "amount_minor": 30000}
	rec = env.request(t, http.MethodPost, "/v1/withdrawals", withdrawal, token, map[string]string{"Idempotency-Key": "withdraw-conflict-key"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create withdrawal status = %d body=%s", rec.Code, rec.Body.String())
	}
	withdrawalID := decodeData(t, rec)["order_id"]
	rec = env.request(t, http.MethodPost, "/v1/withdrawals", withdrawal, token, map[string]string{"Idempotency-Key": "withdraw-conflict-key"})
	if rec.Code != http.StatusCreated || decodeData(t, rec)["order_id"] != withdrawalID {
		t.Fatalf("withdrawal replay status = %d body=%s", rec.Code, rec.Body.String())
	}
	withdrawal["amount_minor"] = 30001
	rec = env.request(t, http.MethodPost, "/v1/withdrawals", withdrawal, token, map[string]string{"Idempotency-Key": "withdraw-conflict-key"})
	assertConflict(rec, "withdrawal")

	if available, frozen := walletBuckets(t, env, token, "CNY"); available != 60000 || frozen != 40000 {
		t.Fatalf("after conflicts available=%v frozen=%v, want 60000/40000", available, frozen)
	}
}

func TestPrivateRoutesRequireAuthentication(t *testing.T) {
	env := newTestEnv(t, testConfig())
	cases := []struct{ method, path string }{
		{http.MethodGet, "/v1/me"},
		{http.MethodGet, "/v1/wallets"},
		{http.MethodPost, "/v1/deposits"},
		{http.MethodPost, "/v1/withdrawals"},
		{http.MethodGet, "/v1/withdrawals/x"},
		{http.MethodPost, "/v1/bets"},
		{http.MethodGet, "/v1/bets/x"},
		{http.MethodGet, "/v1/bets/x/settlement"},
		{http.MethodGet, "/v1/tables/t1/rounds"},
		{http.MethodGet, "/v1/tables/t1/rounds/current"},
	}
	for _, tc := range cases {
		rec := env.request(t, tc.method, tc.path, nil, "", nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s status = %d, want 401", tc.method, tc.path, rec.Code)
		}
		code, _, requestID := decodeError(t, rec)
		if code != "UNAUTHENTICATED" || requestID == "" {
			t.Fatalf("%s %s envelope = %q/%q", tc.method, tc.path, code, requestID)
		}
		if header := rec.Header().Get("X-Request-Id"); header != requestID {
			t.Fatalf("%s %s X-Request-Id %q != body %q", tc.method, tc.path, header, requestID)
		}
	}

	rec := env.request(t, http.MethodGet, "/v1/me", nil, "not-a-real-token", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unknown token status = %d", rec.Code)
	}
}

func TestErrorEnvelopeConsistency(t *testing.T) {
	env := newTestEnv(t, testConfig())
	assertEnvelope := func(rec *httptest.ResponseRecorder, wantStatus int, wantCode string) {
		t.Helper()
		if rec.Code != wantStatus {
			t.Fatalf("status = %d, want %d (body=%s)", rec.Code, wantStatus, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("error body is not JSON: %s", rec.Body.String())
		}
		if len(body) != 3 {
			t.Fatalf("error envelope must only contain code/message/request_id: %v", body)
		}
		if body["code"] != wantCode || body["message"] == "" || body["request_id"] == "" {
			t.Fatalf("unexpected envelope: %v", body)
		}
	}

	rec := env.request(t, http.MethodGet, "/v1/does-not-exist", nil, "", nil)
	assertEnvelope(rec, http.StatusNotFound, "NOT_FOUND")

	rec = env.request(t, http.MethodGet, "/v1/auth/register", nil, "", nil)
	assertEnvelope(rec, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED")

	rec = env.requestRaw(t, http.MethodPost, "/v1/auth/register", "{", "", nil)
	assertEnvelope(rec, http.StatusBadRequest, "BAD_REQUEST")

	env.registerAndLogin(t, "grace", "Str0ng!Passw0rd")
	rec = env.request(t, http.MethodPost, "/v1/auth/register", map[string]any{
		"username": "grace", "password": "Str0ng!Passw0rd",
	}, "", nil)
	assertEnvelope(rec, http.StatusConflict, "USERNAME_TAKEN")
}

func TestRoundsPaginationValidation(t *testing.T) {
	env := newTestEnv(t, testConfig())
	token, _ := env.registerAndLogin(t, "henry", "Str0ng!Passw0rd")
	for _, query := range []string{"limit=501", "limit=abc", "cursor=not-a-number"} {
		rec := env.request(t, http.MethodGet, "/v1/tables/table-1/rounds?"+query, nil, token, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("query %q status = %d body=%s", query, rec.Code, rec.Body.String())
		}
		if code, _, _ := decodeError(t, rec); code != "VALIDATION_FAILED" {
			t.Fatalf("query %q code = %q", query, code)
		}
	}
}

func TestReadyzProbesPostgres(t *testing.T) {
	env := newTestEnv(t, testConfig())

	rec := env.request(t, http.MethodGet, "/healthz", nil, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("healthz status = %d", rec.Code)
	}
	rec = env.request(t, http.MethodGet, "/readyz", nil, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("readyz status = %d body=%s", rec.Code, rec.Body.String())
	}

	closed, err := pgxpool.New(context.Background(), testBaseDSN+"&search_path="+env.authSchema)
	if err != nil {
		t.Fatalf("closed pool: %v", err)
	}
	closed.Close()
	opts := env.opts
	opts.Ready = []Pinger{closed}
	srv, err := NewServer(opts)
	if err != nil {
		t.Fatalf("new server with broken pinger: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("broken readyz status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func walletBuckets(t *testing.T, env *testEnv, token, currency string) (available, frozen float64) {
	t.Helper()
	rec := env.request(t, http.MethodGet, "/v1/wallets", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("wallets status = %d body=%s", rec.Code, rec.Body.String())
	}
	data := decodeData(t, rec)
	wallets, _ := data["wallets"].([]any)
	for _, raw := range wallets {
		wallet, _ := raw.(map[string]any)
		if wallet["currency"] != currency {
			continue
		}
		available, _ = wallet["available_minor"].(float64)
		frozen, _ = wallet["frozen_minor"].(float64)
		return available, frozen
	}
	t.Fatalf("no %s wallet in %v", currency, data)
	return 0, 0
}

func walletAvailable(t *testing.T, env *testEnv, token, currency string) float64 {
	t.Helper()
	available, _ := walletBuckets(t, env, token, currency)
	return available
}
