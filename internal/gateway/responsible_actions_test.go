package gateway

import (
	"net/http"
	"strings"
	"testing"

	"bcgame/internal/promo"
	"bcgame/internal/responsible"
)

// seedPromoCampaign inserts one active, unexpired campaign into the gateway
// promo schema. Without it GET /v1/promotions is empty for every player and the
// marketing-block assertion in the self-exclusion test would be vacuous.
func (e *testEnv) seedPromoCampaign(t *testing.T, id string) {
	t.Helper()
	rules := `{"trigger":{"min_amount_minor":0,"max_amount_minor":0},
		"reward":{"calc":"fixed","fixed_minor":500,"max_reward_minor":500},
		"constraint":{"turnover_multiple":1,"expire_seconds":3600}}`
	if _, err := e.promoPool.Exec(e.ctx, `
		INSERT INTO promo_campaigns (id,tenant_id,code,type,status,rules,per_user_limit,currency,start_at,end_at)
		VALUES ($1,'t1',$1,$2,$3,$4::jsonb,1,'CNY',now() - interval '1 hour', now() + interval '24 hours')`,
		id, promo.CampaignTypeReload, promo.CampaignStatusActive, rules); err != nil {
		t.Fatalf("seed campaign %s: %v", id, err)
	}
}

// TestRGSetLimitAndSelfExclusion drives the player write surface end to end:
// a limit is created, a self-exclusion starts, and the newly active restriction
// blocks a deposit and empties the campaign listing through the shared mapping.
func TestRGSetLimitAndSelfExclusion(t *testing.T) {
	env := newTestEnvWithResponsible(t, responsible.Config{})
	token, _ := env.registerAndLogin(t, "rgactionuser", "password-123")
	env.seedPromoCampaign(t, "rg-campaign-1")

	// A normal player still sees the seeded campaign; otherwise the empty list
	// asserted after self-exclusion would prove nothing.
	resp := env.request(t, http.MethodGet, "/v1/promotions", nil, token, nil)
	if resp.Code != http.StatusOK {
		t.Fatalf("promotions=%d body=%s", resp.Code, resp.Body.String())
	}
	if list := decodeDataList(t, resp); len(list) != 1 {
		t.Fatalf("promotions before exclusion=%v, want exactly the seeded campaign", list)
	}

	body := `{"currency":"CNY","kind":1,"period":1,"value":100000}`
	resp = env.requestRaw(t, http.MethodPost, "/v1/rg/limits", body, token, nil)
	if resp.Code != http.StatusCreated {
		t.Fatalf("limit status=%d body=%s", resp.Code, resp.Body.String())
	}
	if pending, _ := decodeData(t, resp)["pending"].(bool); pending {
		t.Fatalf("first limit should apply immediately: %s", resp.Body.String())
	}

	resp = env.requestRaw(t, http.MethodPost, "/v1/rg/self-exclusion", `{"duration":"permanent","confirm":true}`, token, nil)
	if resp.Code != http.StatusCreated {
		t.Fatalf("exclude status=%d body=%s", resp.Code, resp.Body.String())
	}
	exclusion := decodeData(t, resp)
	if exclusion["ends_at"] != nil {
		t.Fatalf("permanent exclusion ends_at=%v, want null; body=%s", exclusion["ends_at"], resp.Body.String())
	}

	resp = env.requestRaw(t, http.MethodPost, "/v1/deposits",
		`{"channel_id":"bank_cn_01","currency":"CNY","amount_minor":1000}`, token,
		map[string]string{"Idempotency-Key": "rg-deposit-1"})
	if resp.Code != http.StatusForbidden || !strings.Contains(resp.Body.String(), "RG_SELF_EXCLUDED") {
		t.Fatalf("deposit=%d body=%s", resp.Code, resp.Body.String())
	}

	// A self-excluded player receives no campaign listing at all.
	resp = env.request(t, http.MethodGet, "/v1/promotions", nil, token, nil)
	if resp.Code != http.StatusOK {
		t.Fatalf("promotions=%d body=%s", resp.Code, resp.Body.String())
	}
	if list := decodeDataList(t, resp); len(list) != 0 {
		t.Fatalf("promotions=%v, want empty array", list)
	}
}

// TestRGCoolingOffKeepsPromotionsListing proves a cooling-off restricts play but
// does not block marketing: the seeded campaign stays visible, unlike after a
// self-exclusion.
func TestRGCoolingOffKeepsPromotionsListing(t *testing.T) {
	env := newTestEnvWithResponsible(t, responsible.Config{})
	token, _ := env.registerAndLogin(t, "rgcooloffuser", "password-123")
	env.seedPromoCampaign(t, "rg-campaign-2")

	resp := env.requestRaw(t, http.MethodPost, "/v1/rg/cooling-off", `{"duration":"24h"}`, token, nil)
	if resp.Code != http.StatusCreated {
		t.Fatalf("cooling-off=%d body=%s", resp.Code, resp.Body.String())
	}

	resp = env.request(t, http.MethodGet, "/v1/promotions", nil, token, nil)
	if resp.Code != http.StatusOK {
		t.Fatalf("promotions=%d body=%s", resp.Code, resp.Body.String())
	}
	if list := decodeDataList(t, resp); len(list) != 1 {
		t.Fatalf("promotions during cooling-off=%v, want the seeded campaign", list)
	}
}

// TestRGSelfExclusionBlocksLimitChanges pins spec §5 at the HTTP boundary: an
// active self-exclusion refuses both new limit changes and the cancellation of a
// pending one with 409 RG_RESTRICTION_ACTIVE.
func TestRGSelfExclusionBlocksLimitChanges(t *testing.T) {
	env := newTestEnvWithResponsible(t, responsible.Config{})
	token, _ := env.registerAndLogin(t, "rgexcludeduser", "password-123")

	resp := env.requestRaw(t, http.MethodPost, "/v1/rg/limits",
		`{"currency":"CNY","kind":1,"period":1,"value":100000}`, token, nil)
	if resp.Code != http.StatusCreated {
		t.Fatalf("initial limit=%d body=%s", resp.Code, resp.Body.String())
	}
	resp = env.requestRaw(t, http.MethodPost, "/v1/rg/limits",
		`{"currency":"CNY","kind":1,"period":1,"value":200000}`, token, nil)
	if resp.Code != http.StatusCreated {
		t.Fatalf("pending increase=%d body=%s", resp.Code, resp.Body.String())
	}
	change, _ := decodeData(t, resp)["change"].(map[string]any)
	changeID, _ := change["id"].(string)
	if changeID == "" {
		t.Fatalf("no pending change id: %s", resp.Body.String())
	}

	resp = env.requestRaw(t, http.MethodPost, "/v1/rg/self-exclusion",
		`{"duration":"permanent","confirm":true}`, token, nil)
	if resp.Code != http.StatusCreated {
		t.Fatalf("self-exclusion=%d body=%s", resp.Code, resp.Body.String())
	}

	resp = env.requestRaw(t, http.MethodPost, "/v1/rg/limits",
		`{"currency":"CNY","kind":1,"period":1,"value":50000}`, token, nil)
	if resp.Code != http.StatusConflict {
		t.Fatalf("limit change while excluded=%d body=%s", resp.Code, resp.Body.String())
	}
	if code, _, _ := decodeError(t, resp); code != "RG_RESTRICTION_ACTIVE" {
		t.Fatalf("limit change code=%q body=%s", code, resp.Body.String())
	}

	resp = env.request(t, http.MethodDelete, "/v1/rg/limits/changes/"+changeID, nil, token, nil)
	if resp.Code != http.StatusConflict {
		t.Fatalf("cancel while excluded=%d body=%s", resp.Code, resp.Body.String())
	}
	if code, _, _ := decodeError(t, resp); code != "RG_RESTRICTION_ACTIVE" {
		t.Fatalf("cancel code=%q body=%s", code, resp.Body.String())
	}

	// The pending change is still there, so the list stays truthful.
	data := decodeData(t, env.request(t, http.MethodGet, "/v1/rg/status?currency=CNY", nil, token, nil))
	if pending, _ := data["pending"].([]any); len(pending) != 1 {
		t.Fatalf("pending limits=%v, want the still-pending change", data["pending"])
	}
}

// TestRGImmediateLimitResponseCarriesNoChange proves an immediately applied limit
// does not fabricate a pending change: pending is false and change is absent.
func TestRGImmediateLimitResponseCarriesNoChange(t *testing.T) {
	env := newTestEnvWithResponsible(t, responsible.Config{})
	token, _ := env.registerAndLogin(t, "rgimmediateuser", "password-123")

	resp := env.requestRaw(t, http.MethodPost, "/v1/rg/limits",
		`{"currency":"CNY","kind":1,"period":1,"value":100000}`, token, nil)
	if resp.Code != http.StatusCreated {
		t.Fatalf("limit=%d body=%s", resp.Code, resp.Body.String())
	}
	data := decodeData(t, resp)
	if pending, ok := data["pending"].(bool); !ok || pending {
		t.Fatalf("pending=%v, want false; body=%s", data["pending"], resp.Body.String())
	}
	if change, ok := data["change"]; ok {
		t.Fatalf("immediate apply returned a fabricated change=%v; body=%s", change, resp.Body.String())
	}
}

// TestRGLimitPendingAndCancel proves an increase becomes pending and can be
// cancelled, and that cancelling an unknown change is a 404.
func TestRGLimitPendingAndCancel(t *testing.T) {
	env := newTestEnvWithResponsible(t, responsible.Config{})
	token, _ := env.registerAndLogin(t, "rglmtuser", "password-123")

	resp := env.requestRaw(t, http.MethodPost, "/v1/rg/limits",
		`{"currency":"CNY","kind":1,"period":1,"value":100000}`, token, nil)
	if resp.Code != http.StatusCreated {
		t.Fatalf("initial limit=%d body=%s", resp.Code, resp.Body.String())
	}

	resp = env.requestRaw(t, http.MethodPost, "/v1/rg/limits",
		`{"currency":"CNY","kind":1,"period":1,"value":200000}`, token, nil)
	if resp.Code != http.StatusCreated {
		t.Fatalf("increase limit=%d body=%s", resp.Code, resp.Body.String())
	}
	data := decodeData(t, resp)
	if pending, _ := data["pending"].(bool); !pending {
		t.Fatalf("increase should be pending: %s", resp.Body.String())
	}
	change, _ := data["change"].(map[string]any)
	changeID, _ := change["id"].(string)
	if changeID == "" {
		t.Fatalf("no pending change id: %s", resp.Body.String())
	}

	resp = env.request(t, http.MethodDelete, "/v1/rg/limits/changes/"+changeID, nil, token, nil)
	if resp.Code != http.StatusNoContent {
		t.Fatalf("cancel=%d body=%s", resp.Code, resp.Body.String())
	}

	resp = env.request(t, http.MethodDelete, "/v1/rg/limits/changes/doesnotexist", nil, token, nil)
	if resp.Code != http.StatusNotFound {
		t.Fatalf("missing change=%d body=%s", resp.Code, resp.Body.String())
	}
}

// TestRGRestrictionValidation pins the strict payload checks and the error
// envelopes of the player write surface.
func TestRGRestrictionValidation(t *testing.T) {
	env := newTestEnvWithResponsible(t, responsible.Config{})
	token, _ := env.registerAndLogin(t, "rgvaliduser", "password-123")

	t.Run("unknown field", func(t *testing.T) {
		resp := env.requestRaw(t, http.MethodPost, "/v1/rg/cooling-off", `{"duration":"24h","extra":1}`, token, nil)
		if resp.Code != http.StatusBadRequest {
			t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
		}
	})

	t.Run("missing kind", func(t *testing.T) {
		resp := env.requestRaw(t, http.MethodPost, "/v1/rg/limits", `{"currency":"CNY","period":1,"value":1}`, token, nil)
		if resp.Code != http.StatusBadRequest {
			t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
		}
		if code, _, _ := decodeError(t, resp); code != "RG_INVALID_REQUEST" {
			t.Fatalf("code=%q body=%s", code, resp.Body.String())
		}
	})

	t.Run("invalid kind", func(t *testing.T) {
		resp := env.requestRaw(t, http.MethodPost, "/v1/rg/limits", `{"currency":"CNY","kind":9,"period":1,"value":1}`, token, nil)
		if resp.Code != http.StatusBadRequest {
			t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
		}
		if code, _, _ := decodeError(t, resp); code != "RG_INVALID_REQUEST" {
			t.Fatalf("code=%q body=%s", code, resp.Body.String())
		}
	})

	t.Run("unknown cooling-off duration", func(t *testing.T) {
		resp := env.requestRaw(t, http.MethodPost, "/v1/rg/cooling-off", `{"duration":"1h"}`, token, nil)
		if resp.Code != http.StatusUnprocessableEntity {
			t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
		}
		if code, _, _ := decodeError(t, resp); code != "RG_INVALID_REQUEST" {
			t.Fatalf("code=%q body=%s", code, resp.Body.String())
		}
	})

	t.Run("self-exclusion requires confirm", func(t *testing.T) {
		resp := env.requestRaw(t, http.MethodPost, "/v1/rg/self-exclusion", `{"duration":"6m","confirm":false}`, token, nil)
		if resp.Code != http.StatusUnprocessableEntity {
			t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
		}
		if code, _, _ := decodeError(t, resp); code != "RG_INVALID_REQUEST" {
			t.Fatalf("code=%q body=%s", code, resp.Body.String())
		}
	})

	t.Run("unknown self-exclusion duration", func(t *testing.T) {
		resp := env.requestRaw(t, http.MethodPost, "/v1/rg/self-exclusion", `{"duration":"2y","confirm":true}`, token, nil)
		if resp.Code != http.StatusUnprocessableEntity {
			t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
		}
	})

	t.Run("duplicate cooling-off conflicts", func(t *testing.T) {
		resp := env.requestRaw(t, http.MethodPost, "/v1/rg/cooling-off", `{"duration":"7d"}`, token, nil)
		if resp.Code != http.StatusCreated {
			t.Fatalf("first cooling-off=%d body=%s", resp.Code, resp.Body.String())
		}
		resp = env.requestRaw(t, http.MethodPost, "/v1/rg/cooling-off", `{"duration":"24h"}`, token, nil)
		if resp.Code != http.StatusConflict {
			t.Fatalf("second cooling-off=%d body=%s", resp.Code, resp.Body.String())
		}
		if code, _, _ := decodeError(t, resp); code != "RG_RESTRICTION_ACTIVE" {
			t.Fatalf("code=%q body=%s", code, resp.Body.String())
		}
	})

	t.Run("unauthenticated", func(t *testing.T) {
		resp := env.requestRaw(t, http.MethodPost, "/v1/rg/self-exclusion", `{"duration":"permanent","confirm":true}`, "", nil)
		if resp.Code != http.StatusUnauthorized {
			t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
		}
	})
}
