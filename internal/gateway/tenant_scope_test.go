package gateway

import (
	"net/http"
	"testing"
	"time"
)

func TestAgentAndVIPReadsUseAuthenticatedTenant(t *testing.T) {
	env := newTestEnv(t, testConfig())
	if _, err := env.ledgerPool.Exec(env.ctx, `INSERT INTO tenants (id,name,base_currency) VALUES ('t2','second','CNY')`); err != nil {
		t.Fatal(err)
	}
	token, agentID := env.registerAndLoginForTenant(t, "t2", "tenant2agent", "Str0ng!Passw0rd")
	_, childID := env.registerAndLoginForTenant(t, "t2", "tenant2child", "Str0ng!Passw0rd")
	period := time.Now().UTC().Format("2006-01")
	if _, err := env.agentPool.Exec(env.ctx, `
		INSERT INTO agents (tenant_id,user_id,parent_id,code)
		VALUES ('t2',$1,NULL,'agent02'),('t2',$2,$1,'child02')`, agentID, childID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.agentPool.Exec(env.ctx, `
		INSERT INTO commission_records (id,tenant_id,agent_id,period,currency,basis,rate_bp,base_minor,amount_minor)
		VALUES ('tenant2-commission','t2',$1,$2,'CNY',2,100,2000,200)`, agentID, period); err != nil {
		t.Fatal(err)
	}
	if _, err := env.vipPool.Exec(env.ctx, `
		INSERT INTO vip_tiers (tenant_id,level,name,min_turnover_minor,rebate_bp) VALUES ('t2',2,'Tenant Two Gold',0,250)`); err != nil {
		t.Fatal(err)
	}
	if _, err := env.vipPool.Exec(env.ctx, `
		INSERT INTO vip_members (tenant_id,user_id,level,turnover_minor,currency) VALUES ('t2',$1,2,0,'CNY')`, agentID); err != nil {
		t.Fatal(err)
	}

	rec := env.request(t, http.MethodGet, "/v1/agent/summary?period="+period, nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("tenant2 agent summary = %d %s", rec.Code, rec.Body.String())
	}
	summary := decodeData(t, rec)
	if summary["code"] != "agent02" || summary["downline_count"] != float64(1) {
		t.Fatalf("agent summary used the wrong tenant: %#v", summary)
	}
	assertWireMoney(t, summary["commission"], 200, "CNY")

	rec = env.request(t, http.MethodGet, "/v1/agent/subordinates?period="+period, nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("tenant2 subordinates = %d %s", rec.Code, rec.Body.String())
	}
	downlines := decodeDataList(t, rec)
	if len(downlines) != 1 || downlines[0].(map[string]any)["id"] != childID {
		t.Fatalf("subordinates used the wrong tenant: %#v", downlines)
	}

	rec = env.request(t, http.MethodGet, "/v1/agent/commissions?days=30", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("tenant2 commissions = %d %s", rec.Code, rec.Body.String())
	}
	reports := decodeDataList(t, rec)
	if len(reports) != 1 {
		t.Fatalf("commissions used the wrong tenant: %#v", reports)
	}
	assertWireMoney(t, reports[0].(map[string]any)["commission"], 200, "CNY")

	rec = env.request(t, http.MethodGet, "/v1/me", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("tenant2 me = %d %s", rec.Code, rec.Body.String())
	}
	me := decodeData(t, rec)
	vip, _ := me["vip_detail"].(map[string]any)
	agent, _ := me["agent"].(map[string]any)
	if me["tenant_id"] != "t2" || me["vip"] != float64(2) || vip["name"] != "Tenant Two Gold" || agent["code"] != "agent02" {
		t.Fatalf("me extensions used the wrong tenant: %#v", me)
	}
}

func TestRegistrationIdempotencyKeyIsScopedByTenant(t *testing.T) {
	env := newTestEnv(t, testConfig())
	if _, err := env.ledgerPool.Exec(env.ctx, `INSERT INTO tenants (id,name,base_currency) VALUES ('t2','second','CNY')`); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"username": "samename", "password": "Str0ng!Passw0rd"}
	headers := map[string]string{"Idempotency-Key": "shared-registration-key"}
	first := env.request(t, http.MethodPost, "/v1/auth/register", body, "", headers)
	second := env.request(t, http.MethodPost, "/v1/auth/register", map[string]any{
		"tenant_id": "t2", "username": "samename", "password": "Str0ng!Passw0rd",
	}, "", headers)
	if first.Code != http.StatusCreated || second.Code != http.StatusCreated {
		t.Fatalf("tenant registrations = %d/%d: %s / %s", first.Code, second.Code, first.Body.String(), second.Body.String())
	}
	firstData, secondData := decodeData(t, first), decodeData(t, second)
	if firstData["user_id"] == secondData["user_id"] || firstData["access_token"] == secondData["access_token"] {
		t.Fatalf("registration replayed across tenants: %#v / %#v", firstData, secondData)
	}
}
