package gateway

import (
	"net/http"
	"testing"
)

func TestWalletsExposeServerWageringProgress(t *testing.T) {
	env := newTestEnv(t, testConfig())
	token, userID := env.registerAndLogin(t, "wageringwallet", "Str0ng!Passw0rd")
	env.fundWallet(t, "t1", userID, "CNY", 10_000)
	if _, err := env.promoPool.Exec(env.ctx, `
		INSERT INTO promo_campaigns (id,tenant_id,code,type,status,rules,start_at,end_at,currency)
		VALUES ('wallet-campaign','t1','wallet-campaign',2,3,'{}',now()-interval '1 hour',now()+interval '1 hour','CNY')`); err != nil {
		t.Fatal(err)
	}
	if _, err := env.promoPool.Exec(env.ctx, `
		INSERT INTO promo_grants (id,tenant_id,user_id,campaign_id,reward_minor,currency,status,idempotency_key,journal_no,expire_at,issued_at)
		VALUES ('wallet-grant','t1',$1,'wallet-campaign',1000,'CNY',2,'wallet-grant-key','wallet-grant-journal',now()+interval '1 hour',now())`, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.promoPool.Exec(env.ctx, `
		INSERT INTO promo_wagering (grant_id,required_minor,accrued_minor,status)
		VALUES ('wallet-grant',2000,500,1)`); err != nil {
		t.Fatal(err)
	}

	rec := env.request(t, http.MethodGet, "/v1/wallets", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("wallets status = %d body=%s", rec.Code, rec.Body.String())
	}
	data := decodeData(t, rec)
	wallets, _ := data["wallets"].([]any)
	for _, raw := range wallets {
		wallet, _ := raw.(map[string]any)
		if wallet["currency"] != "CNY" {
			continue
		}
		if wallet["wagering_required_minor"] != float64(2000) || wallet["wagering_accrued_minor"] != float64(500) {
			t.Fatalf("wallet wagering progress = %#v", wallet)
		}
		return
	}
	t.Fatalf("CNY wallet not found: %#v", data)
}
