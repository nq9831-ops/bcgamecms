package support

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"bcgame/internal/api"
)

func jsonUnmarshalTest(data []byte, out any) error {
	return json.Unmarshal(data, out)
}

func TestSensitiveDetectionAndEscalation(t *testing.T) {
	hits := AnalyzeMessage("我在洗钱，别威胁我")
	var found bool
	for _, hit := range hits {
		if hit.Kind == "money_laundering" {
			found = true
		}
	}
	if !found {
		t.Fatalf("money laundering not detected: %+v", hits)
	}
	social := AnalyzeMessage("请把验证码发给我，并修改收款账户")
	var socialFound bool
	for _, hit := range social {
		if hit.Kind == "social_engineering" {
			socialFound = true
		}
	}
	if !socialFound {
		t.Fatalf("social engineering not detected: %+v", social)
	}
}

func TestSensitiveMessageEscalatesAndFalsePositiveCanBeMarked(t *testing.T) {
	env := setupCSSession(t)
	ctx := api.WithIdentity(context.Background(), api.Identity{TenantID: "t1", UserID: "u1"})
	session := createCSSession(t, env, ctx, map[string]any{"channel": "h5"}, nil)
	rec := sendCSMessage(t, env, ctx, session.ID, map[string]any{
		"content_type": "text/plain", "content": "有人威胁我，还让我洗钱",
	}, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("sensitive message: %d %s", rec.Code, rec.Body.String())
	}
	var hits []SensitiveHit
	if err := jsonUnmarshalTest(rec.Body.Bytes(), &struct {
		Risks *[]SensitiveHit `json:"risks"`
	}{Risks: &hits}); err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 {
		t.Fatal("sensitive message must return risks")
	}
	detail, err := env.store.GetSession(context.Background(), "t1", session.ID)
	if err != nil || !detail.Escalated {
		t.Fatalf("session must be escalated: %+v %v", detail, err)
	}
	var alertID int64
	if err := env.pool.QueryRow(context.Background(), `SELECT id FROM support_session_alerts WHERE tenant_id='t1' AND session_id=$1 LIMIT 1`, session.ID).Scan(&alertID); err != nil {
		t.Fatal(err)
	}
	agentCtx := WithAgentContext(context.Background(), "t1", "a1")
	mark := csRequest(t, env, agentCtx, http.MethodPost, "/v1/support/sessions/"+session.ID+"/false-positive", map[string]any{
		"alert_id": alertID, "reason": "客户在描述游戏剧情",
	}, nil)
	if mark.Code != http.StatusOK {
		t.Fatalf("mark false positive: %d %s", mark.Code, mark.Body.String())
	}
	var falsePositive bool
	if err := env.pool.QueryRow(context.Background(), `SELECT false_positive FROM support_session_alerts WHERE id=$1`, alertID).Scan(&falsePositive); err != nil {
		t.Fatal(err)
	}
	if !falsePositive {
		t.Fatal("alert not marked false positive")
	}
	body := csRequest(t, env, agentCtx, http.MethodGet, "/v1/support/sessions/"+session.ID+"/alerts", nil, nil)
	if body.Code != http.StatusOK || !strings.Contains(body.Body.String(), "false_positive") {
		t.Fatalf("alerts: %d %s", body.Code, body.Body.String())
	}
}
