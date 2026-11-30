package gateway

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"bcgame/internal/responsible"
)

// rgActivityConfig enables a one-minute online reminder so the heartbeat tests
// do not have to advance the clock by hours.
func rgActivityConfig() responsible.Config {
	return responsible.Config{
		OnlineReminder:      time.Minute,
		SessionActiveWindow: 5 * time.Minute,
		HeartbeatMaxGap:     2 * time.Minute,
	}
}

// reminderIDs extracts the reminder ids of an activity response.
func reminderIDs(t *testing.T, body map[string]any) []string {
	t.Helper()
	items, ok := body["reminders"].([]any)
	if !ok {
		t.Fatalf("reminders is not an array: %v", body)
	}
	ids := make([]string, 0, len(items))
	for _, item := range items {
		reminder, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("reminder is not an object: %v", item)
		}
		id, _ := reminder["id"].(string)
		ids = append(ids, id)
	}
	return ids
}

// TestRGActivityDedupesReminder proves the online reminder appears once the
// heartbeat crosses the configured threshold, is never duplicated on later
// heartbeats, and disappears after it is acknowledged.
func TestRGActivityDedupesReminder(t *testing.T) {
	env := newTestEnvWithResponsible(t, rgActivityConfig())
	token, _ := env.registerAndLogin(t, "rgactivityuser", "password-123")

	resp := env.requestRaw(t, http.MethodPost, "/v1/rg/activity", `{"session_id":"s1"}`, token, nil)
	if resp.Code != http.StatusOK {
		t.Fatalf("first=%d body=%s", resp.Code, resp.Body.String())
	}
	if ids := reminderIDs(t, decodeData(t, resp)); len(ids) != 0 {
		t.Fatalf("first heartbeat reminders=%v, want none", ids)
	}

	env.rgClock.now = env.rgClock.now.Add(2 * time.Minute)
	resp = env.requestRaw(t, http.MethodPost, "/v1/rg/activity", `{"session_id":"s1"}`, token, nil)
	if resp.Code != http.StatusOK {
		t.Fatalf("second=%d body=%s", resp.Code, resp.Body.String())
	}
	if !strings.Contains(resp.Body.String(), "online_time") {
		t.Fatalf("body=%s", resp.Body.String())
	}
	ids := reminderIDs(t, decodeData(t, resp))
	if len(ids) != 1 {
		t.Fatalf("reminders=%v, want one", ids)
	}

	// One more heartbeat past the threshold keeps exactly the same reminder.
	env.rgClock.now = env.rgClock.now.Add(time.Minute)
	resp = env.requestRaw(t, http.MethodPost, "/v1/rg/activity", `{"session_id":"s1"}`, token, nil)
	if resp.Code != http.StatusOK {
		t.Fatalf("third=%d body=%s", resp.Code, resp.Body.String())
	}
	deduped := reminderIDs(t, decodeData(t, resp))
	if len(deduped) != 1 || deduped[0] != ids[0] {
		t.Fatalf("deduped reminders=%v, want [%s]", deduped, ids[0])
	}

	resp = env.request(t, http.MethodPost, "/v1/rg/reminders/"+ids[0]+"/ack", nil, token, nil)
	if resp.Code != http.StatusNoContent {
		t.Fatalf("ack=%d body=%s", resp.Code, resp.Body.String())
	}

	env.rgClock.now = env.rgClock.now.Add(time.Minute)
	resp = env.requestRaw(t, http.MethodPost, "/v1/rg/activity", `{"session_id":"s1"}`, token, nil)
	if resp.Code != http.StatusOK {
		t.Fatalf("fourth=%d body=%s", resp.Code, resp.Body.String())
	}
	if ids := reminderIDs(t, decodeData(t, resp)); len(ids) != 0 {
		t.Fatalf("after ack reminders=%v, want none", ids)
	}
}

// TestRGActivityValidation pins the heartbeat payload checks and the reminder
// ownership rule.
func TestRGActivityValidation(t *testing.T) {
	env := newTestEnvWithResponsible(t, rgActivityConfig())
	token, _ := env.registerAndLogin(t, "rgactvalid", "password-123")
	otherToken, _ := env.registerAndLogin(t, "rgactother", "password-123")

	for name, raw := range map[string]string{
		"missing session": `{}`,
		"empty session":   `{"session_id":""}`,
		"space":           `{"session_id":"a b"}`,
		"slash":           `{"session_id":"a/b"}`,
		"too long":        `{"session_id":"` + strings.Repeat("a", 65) + `"}`,
		"unknown field":   `{"session_id":"s1","extra":1}`,
		"invalid json":    `{"session_id":`,
	} {
		t.Run(name, func(t *testing.T) {
			resp := env.requestRaw(t, http.MethodPost, "/v1/rg/activity", raw, token, nil)
			if resp.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
			}
			if code, _, _ := decodeError(t, resp); code != "RG_INVALID_REQUEST" && code != "BAD_REQUEST" {
				t.Fatalf("code=%q body=%s", code, resp.Body.String())
			}
		})
	}

	resp := env.requestRaw(t, http.MethodPost, "/v1/rg/activity", `{"session_id":"valid-session_1"}`, token, nil)
	if resp.Code != http.StatusOK {
		t.Fatalf("valid session=%d body=%s", resp.Code, resp.Body.String())
	}

	env.rgClock.now = env.rgClock.now.Add(2 * time.Minute)
	resp = env.requestRaw(t, http.MethodPost, "/v1/rg/activity", `{"session_id":"valid-session_1"}`, token, nil)
	if resp.Code != http.StatusOK {
		t.Fatalf("second beat=%d body=%s", resp.Code, resp.Body.String())
	}
	ids := reminderIDs(t, decodeData(t, resp))
	if len(ids) != 1 {
		t.Fatalf("reminders=%v, want one", ids)
	}

	// A reminder owned by another user is a 404, and so is an unknown id.
	for _, target := range []string{ids[0], "unknown-reminder"} {
		resp = env.request(t, http.MethodPost, "/v1/rg/reminders/"+target+"/ack", nil, otherToken, nil)
		if resp.Code != http.StatusNotFound {
			t.Fatalf("foreign ack %s=%d body=%s", target, resp.Code, resp.Body.String())
		}
	}
}
