package gateway

import (
	"net/http"
	"testing"

	"bcgame/internal/api"
)

func TestWithdrawalUsesServerMethodFeeAndRejectsInvalidMethods(t *testing.T) {
	env := newTestEnv(t, testConfig())
	token, userID := env.registerAndLogin(t, "methodfeeuser", "Str0ng!Passw0rd")
	env.fundWallet(t, "t1", userID, "CNY", 100_000)
	env.seedPayee(t, userID)
	if _, err := env.withdrawPool.Exec(env.ctx, `
		UPDATE withdraw_methods SET fee_bp=125,fee_minor=5 WHERE id='wm-bank-cny';
		INSERT INTO withdraw_methods (id,tenant_id,code,name,method,currency,min_minor,max_minor,fee_bp,fee_minor,status)
		VALUES ('wm-foreign','t2','foreign','Foreign','bank','CNY',100,1000000,0,0,1)`); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, methodID, wantCode string
	}{
		{name: "missing method", wantCode: api.CodeValidationFailed},
		{name: "unknown method", methodID: "wm-missing", wantCode: "METHOD_NOT_FOUND"},
		{name: "foreign tenant method", methodID: "wm-foreign", wantCode: "METHOD_NOT_FOUND"},
		{name: "payee method mismatch", methodID: "wm-alipay-cny", wantCode: "METHOD_NOT_FOUND"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{
				"payee_id": "payee-1", "currency": "CNY", "amount_minor": 8_000, "fee_minor": 1,
			}
			if tc.methodID != "" {
				body["method_id"] = tc.methodID
			}
			rec := env.request(t, http.MethodPost, "/v1/withdrawals", body, token,
				map[string]string{"Idempotency-Key": "invalid-" + tc.name})
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("invalid method status = %d body=%s", rec.Code, rec.Body.String())
			}
			if code, _, _ := decodeError(t, rec); code != tc.wantCode {
				t.Fatalf("invalid method code = %q, want %s", code, tc.wantCode)
			}
		})
	}
	var orders int
	if err := env.withdrawPool.QueryRow(env.ctx, `SELECT count(*) FROM withdrawal_orders WHERE user_id=$1`, userID).Scan(&orders); err != nil {
		t.Fatal(err)
	}
	if orders != 0 {
		t.Fatalf("invalid methods created %d orders", orders)
	}

	body := map[string]any{
		"method_id": "wm-bank-cny", "payee_id": "payee-1", "currency": "CNY",
		"amount_minor": 8_000, "fee_minor": 1,
	}
	headers := map[string]string{"Idempotency-Key": "server-fee-key"}
	rec := env.request(t, http.MethodPost, "/v1/withdrawals", body, token, headers)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create with method = %d body=%s", rec.Code, rec.Body.String())
	}
	data := decodeData(t, rec)
	if data["fee_minor"] != float64(105) {
		t.Fatalf("response fee = %#v, want server-derived 105", data["fee_minor"])
	}
	orderID, _ := data["order_id"].(string)
	if orderID == "" {
		t.Fatalf("missing order id: %#v", data)
	}

	body["method_id"] = "wm-alipay-cny"
	mismatchedReplay := env.request(t, http.MethodPost, "/v1/withdrawals", body, token, headers)
	if mismatchedReplay.Code != http.StatusConflict {
		t.Fatalf("changed method replay = %d body=%s", mismatchedReplay.Code, mismatchedReplay.Body.String())
	}
	body["method_id"] = "wm-bank-cny"

	if _, err := env.withdrawPool.Exec(env.ctx, `UPDATE withdraw_methods SET status=2 WHERE id='wm-bank-cny'`); err != nil {
		t.Fatal(err)
	}
	body["fee_minor"] = 999_999
	replay := env.request(t, http.MethodPost, "/v1/withdrawals", body, token, headers)
	if replay.Code != http.StatusCreated || decodeData(t, replay)["order_id"] != orderID {
		t.Fatalf("fee-only retry = %d body=%s", replay.Code, replay.Body.String())
	}
	if decodeData(t, replay)["fee_minor"] != float64(105) {
		t.Fatalf("replay trusted client fee: %#v", decodeData(t, replay))
	}

	var storedFee int64
	if err := env.withdrawPool.QueryRow(env.ctx, `SELECT fee_minor FROM withdrawal_orders WHERE id=$1`, orderID).Scan(&storedFee); err != nil {
		t.Fatal(err)
	}
	if storedFee != 105 {
		t.Fatalf("stored fee = %d, want 105", storedFee)
	}

	body["amount_minor"] = 8_001
	conflict := env.request(t, http.MethodPost, "/v1/withdrawals", body, token, headers)
	if conflict.Code != http.StatusConflict {
		t.Fatalf("changed amount status = %d body=%s", conflict.Code, conflict.Body.String())
	}
	if code, _, _ := decodeError(t, conflict); code != api.CodeConflict {
		t.Fatalf("changed amount code = %q, want CONFLICT", code)
	}
}
