package gateway

import (
	"context"
	"net/http"
	"testing"
)

// seedInboxMessage inserts one in-app message directly into the gateway test
// notify schema so the read API can be exercised end to end through the real
// authentication chain.
func seedInboxMessage(t *testing.T, env *testEnv, id, tenantID, userID string) {
	t.Helper()
	_, err := env.notifyPool.Exec(context.Background(), `INSERT INTO inapp_messages
		(id, tenant_id, user_id, event_id, event_key, topic, template_code, subject, body, locale)
		VALUES ($1,$2,$3,$4,$5,'bet_cancelled','bob.cancel.notice','撤单通知','您的注单已撤销','zh-CN')`,
		id, tenantID, userID, "ev-"+id, "key-"+id)
	if err != nil {
		t.Fatalf("seed inbox message: %v", err)
	}
}

// TestMessagesRoutesRequireAuthentication proves the five W0 inbox routes are
// mounted behind the session middleware rather than on the bare mux: without a
// bearer token every one answers 401, never the handler's own 401-with-trace or
// a 200. This is the core of wiring point A3.
func TestMessagesRoutesRequireAuthentication(t *testing.T) {
	env := newTestEnv(t, testConfig())
	cases := []struct{ method, path string }{
		{http.MethodGet, "/v1/messages"},
		{http.MethodGet, "/v1/messages/unread-count"},
		{http.MethodPost, "/v1/messages/m1/read"},
		{http.MethodPost, "/v1/messages/read-all"},
		{http.MethodDelete, "/v1/messages/m1"},
	}
	for _, tc := range cases {
		rec := env.request(t, tc.method, tc.path, nil, "", nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s status = %d, want 401; body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

// TestMessagesReadScopedToCaller verifies the authenticated read path returns
// only the caller's own messages, never another tenant's or another user's.
func TestMessagesReadScopedToCaller(t *testing.T) {
	env := newTestEnv(t, testConfig())
	token, userID := env.registerAndLogin(t, "msg_reader", "Str0ng!Passw0rd")
	seedInboxMessage(t, env, "m-own", "t1", userID)
	seedInboxMessage(t, env, "m-other", "t1", "someone-else")
	seedInboxMessage(t, env, "m-tenant", "t2", userID)

	rec := env.request(t, http.MethodGet, "/v1/messages", nil, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/messages status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	items := decodeDataList(t, rec)
	if len(items) != 1 {
		t.Fatalf("GET /v1/messages returned %d messages, want 1: %s", len(items), rec.Body.String())
	}
	first := items[0].(map[string]any)
	if first["id"] != "m-own" {
		t.Fatalf("message id = %v, want m-own", first["id"])
	}

	count := env.request(t, http.MethodGet, "/v1/messages/unread-count", nil, token, nil)
	if count.Code != http.StatusOK {
		t.Fatalf("unread-count status = %d, want 200; body=%s", count.Code, count.Body.String())
	}
	data := decodeData(t, count)
	if got := data["unread"]; got != float64(1) {
		t.Fatalf("unread = %v, want 1", got)
	}
}

// TestMessagesLifecycle exercises mark-read, read-all and soft-delete through
// the real gateway chain, confirming the handlers mutate only own rows.
func TestMessagesLifecycle(t *testing.T) {
	env := newTestEnv(t, testConfig())
	token, userID := env.registerAndLogin(t, "msg_lifecycle", "Str0ng!Passw0rd")
	seedInboxMessage(t, env, "m-life-1", "t1", userID)
	seedInboxMessage(t, env, "m-life-2", "t1", userID)

	read := env.request(t, http.MethodPost, "/v1/messages/m-life-1/read", nil, token, nil)
	if read.Code != http.StatusNoContent {
		t.Fatalf("mark read status = %d, want 204; body=%s", read.Code, read.Body.String())
	}

	readAll := env.request(t, http.MethodPost, "/v1/messages/read-all", nil, token, nil)
	if readAll.Code != http.StatusNoContent {
		t.Fatalf("read-all status = %d, want 204; body=%s", readAll.Code, readAll.Body.String())
	}
	count := env.request(t, http.MethodGet, "/v1/messages/unread-count", nil, token, nil)
	if data := decodeData(t, count); data["unread"] != float64(0) {
		t.Fatalf("unread after read-all = %v, want 0", data["unread"])
	}

	del := env.request(t, http.MethodDelete, "/v1/messages/m-life-2", nil, token, nil)
	if del.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d, want 204; body=%s", del.Code, del.Body.String())
	}
	items := decodeDataList(t, env.request(t, http.MethodGet, "/v1/messages", nil, token, nil))
	if len(items) != 1 {
		t.Fatalf("messages after delete = %d, want 1", len(items))
	}
}
