package gateway

import (
	"net/http"
	"strings"
	"testing"

	"bcgame/internal/responsible"
)

// TestRGSetLimitAndSelfExclusion drives the player write surface end to end:
// a limit is created, a self-exclusion starts, and the newly active restriction
// blocks a deposit through the shared violation mapping.
func TestRGSetLimitAndSelfExclusion(t *testing.T) {
	env := newTestEnvWithResponsible(t, responsible.Config{})
	token, _ := env.registerAndLogin(t, "rgactionuser", "password-123")

	body := `{"currency":"CNY","kind":1,"period":1,"value":100000}`
	resp := env.requestRaw(t, http.MethodPost, "/v1/rg/limits", body, token, nil)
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
