package gateway

import (
	"net/http"
	"testing"
)

// 重放缓存的提现单时必须返回订单真实状态，而不是永远 PENDING。
func TestWithdrawalReplayReturnsStoredStatus(t *testing.T) {
	env := newTestEnv(t, testConfig())
	token, userID := env.registerAndLogin(t, "frank", "Str0ng!Passw0rd")
	env.fundWallet(t, "t1", userID, "CNY", 100000)
	env.seedPayee(t, userID)

	body := map[string]any{"payee_id": "payee-1", "method_id": "wm-bank-cny", "currency": "CNY", "amount_minor": 30000}
	headers := map[string]string{"Idempotency-Key": "wd-replay-status"}
	rec := env.request(t, http.MethodPost, "/v1/withdrawals", body, token, headers)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create withdrawal status = %d body=%s", rec.Code, rec.Body.String())
	}
	data := decodeData(t, rec)
	orderID, _ := data["order_id"].(string)
	feeMinor, _ := data["fee_minor"].(float64)

	rec = env.request(t, http.MethodPost, "/v1/withdrawals", body, token, headers)
	if rec.Code != http.StatusCreated {
		t.Fatalf("replay status = %d body=%s", rec.Code, rec.Body.String())
	}
	replay := decodeData(t, rec)
	if replay["status"] != "PENDING" || replay["status_text"] != "PENDING" {
		t.Fatalf("pending replay status = %v/%v", replay["status"], replay["status_text"])
	}

	if _, err := env.withdrawPool.Exec(env.ctx, `UPDATE withdrawal_orders SET status = 4 WHERE id = $1`, orderID); err != nil {
		t.Fatalf("advance order status: %v", err)
	}

	rec = env.request(t, http.MethodPost, "/v1/withdrawals", body, token, headers)
	if rec.Code != http.StatusCreated {
		t.Fatalf("replay after status change = %d body=%s", rec.Code, rec.Body.String())
	}
	replay = decodeData(t, rec)
	if replay["order_id"] != orderID || replay["status"] != "PAYING" || replay["status_text"] != "PAYING" {
		t.Fatalf("replay should expose stored status: %v", replay)
	}
	if replay["status_code"] != float64(4) {
		t.Fatalf("replay status_code = %v, want 4", replay["status_code"])
	}
	if replay["fee_minor"] != feeMinor {
		t.Fatalf("replay fee = %v, want %v", replay["fee_minor"], feeMinor)
	}
	if available, frozen := walletBuckets(t, env, token, "CNY"); available != 70000 || frozen != 30000 {
		t.Fatalf("replay changed buckets available=%v frozen=%v", available, frozen)
	}
}

// 上一次请求在落单后、冻结前中断时，同键重放要补做冻结且不能重复冻结。
func TestWithdrawalReplayResumesMissingFreeze(t *testing.T) {
	env := newTestEnv(t, testConfig())
	token, userID := env.registerAndLogin(t, "grace", "Str0ng!Passw0rd")
	env.fundWallet(t, "t1", userID, "CNY", 100000)
	env.seedPayee(t, userID)

	body := map[string]any{"payee_id": "payee-1", "method_id": "wm-bank-cny", "currency": "CNY", "amount_minor": 30000}
	rec := env.request(t, http.MethodPost, "/v1/withdrawals", body, token, map[string]string{"Idempotency-Key": "wd-first"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create withdrawal status = %d body=%s", rec.Code, rec.Body.String())
	}
	feeMinor, _ := decodeData(t, rec)["fee_minor"].(float64)

	if _, err := env.withdrawPool.Exec(env.ctx, `
		INSERT INTO withdrawal_orders (id, tenant_id, user_id, payee_id, method_id, amount_minor, fee_minor, currency, status, idempotency_key)
		VALUES ('wd-orphan', 't1', $1, 'payee-1', 'wm-bank-cny', 20000, $2, 'CNY', 1, 'wd-orphan-key')`,
		userID, int64(feeMinor)); err != nil {
		t.Fatalf("seed orphan claim: %v", err)
	}
	if available, frozen := walletBuckets(t, env, token, "CNY"); available != 70000 || frozen != 30000 {
		t.Fatalf("seeded buckets available=%v frozen=%v", available, frozen)
	}

	replayBody := map[string]any{"payee_id": "payee-1", "method_id": "wm-bank-cny", "currency": "CNY", "amount_minor": 20000}
	headers := map[string]string{"Idempotency-Key": "wd-orphan-key"}
	rec = env.request(t, http.MethodPost, "/v1/withdrawals", replayBody, token, headers)
	if rec.Code != http.StatusCreated {
		t.Fatalf("resume freeze status = %d body=%s", rec.Code, rec.Body.String())
	}
	data := decodeData(t, rec)
	if data["order_id"] != "wd-orphan" || data["status"] != "PENDING" {
		t.Fatalf("resume response = %v", data)
	}
	if available, frozen := walletBuckets(t, env, token, "CNY"); available != 50000 || frozen != 50000 {
		t.Fatalf("resume did not freeze once available=%v frozen=%v", available, frozen)
	}

	rec = env.request(t, http.MethodPost, "/v1/withdrawals", replayBody, token, headers)
	if rec.Code != http.StatusCreated {
		t.Fatalf("second replay status = %d body=%s", rec.Code, rec.Body.String())
	}
	if available, frozen := walletBuckets(t, env, token, "CNY"); available != 50000 || frozen != 50000 {
		t.Fatalf("second replay double froze available=%v frozen=%v", available, frozen)
	}
}
