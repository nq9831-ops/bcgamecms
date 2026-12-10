package support

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"bcgame/internal/api"
)

func TestQuickReplyVariablesWhitelistAndRendering(t *testing.T) {
	env := setupCSSession(t)
	ctx := api.WithIdentity(context.Background(), api.Identity{TenantID: "t1", UserID: "u1"})
	rec := csRequest(t, env, ctx, http.MethodPost, "/v1/support/quick-replies", map[string]any{
		"id": "qr1", "title": "问候", "body": "您好 {{nickname}}，关于单号 {{order_no}} 我们已收到。",
		"variables": []string{"nickname", "order_no"},
	}, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create quick reply: %d %s", rec.Code, rec.Body.String())
	}
	render := csRequest(t, env, ctx, http.MethodPost, "/v1/support/quick-replies/qr1/render", map[string]any{
		"variables": map[string]string{"nickname": "小明", "order_no": "OD1"},
	}, nil)
	if render.Code != http.StatusOK {
		t.Fatalf("render: %d %s", render.Code, render.Body.String())
	}
	var out struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(render.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Text != "您好 小明，关于单号 OD1 我们已收到。" {
		t.Fatalf("rendered = %q", out.Text)
	}
	missing := csRequest(t, env, ctx, http.MethodPost, "/v1/support/quick-replies/qr1/render", map[string]any{
		"variables": map[string]string{"nickname": "小明"},
	}, nil)
	if missing.Code != http.StatusUnprocessableEntity {
		t.Fatalf("missing variable status: %d %s", missing.Code, missing.Body.String())
	}
	if body := missing.Body.String(); !strings.Contains(body, "order_no") {
		t.Fatalf("missing variable not reported: %q", body)
	}
	if rec := csRequest(t, env, ctx, http.MethodPost, "/v1/support/quick-replies", map[string]any{
		"id": "qr2", "title": "坏话术", "body": "{{password}}", "variables": []string{"password"},
	}, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("variable whitelist: %d %s", rec.Code, rec.Body.String())
	}
}
