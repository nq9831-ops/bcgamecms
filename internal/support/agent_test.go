package support

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"bcgame/internal/api"
)

type csAgent struct {
	TenantID       string     `json:"tenant_id"`
	AgentID        string     `json:"agent_id"`
	Status         int16      `json:"status"`
	SkillGroups    []string   `json:"skill_groups"`
	MaxSessions    int        `json:"max_sessions"`
	LastSeenAt     *time.Time `json:"last_seen_at"`
	ActiveSessions int        `json:"active_sessions"`
}

func upsertAgent(t *testing.T, env *testCSSessionEnv, tenantID, agentID string, status int16, groups []string, maxSessions int) *Agent {
	t.Helper()
	agent, err := env.store.UpsertAgent(context.Background(), tenantID, agentID, status, groups, maxSessions)
	if err != nil {
		t.Fatalf("upsert agent %s: %v", agentID, err)
	}
	return agent
}

func TestAgentDefaultsAndMaxSessions(t *testing.T) {
	env := setupCSSession(t)
	agent := upsertAgent(t, env, "t1", "a1", AgentStatusOnline, []string{"deposit"}, 0)
	if agent.MaxSessions != 5 {
		t.Fatalf("default max_sessions = %d, want 5", agent.MaxSessions)
	}
	if _, err := env.store.UpsertAgent(context.Background(), "t1", "bad", AgentStatusOnline, nil, -1); err == nil {
		t.Fatal("negative max_sessions must fail")
	}
	ctx := WithAgentContext(context.Background(), "t1", "a1")
	rec := csRequest(t, env, ctx, http.MethodPost, "/v1/support/agents/me/heartbeat", map[string]any{}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("heartbeat: %d %s", rec.Code, rec.Body.String())
	}
	rec = csRequest(t, env, ctx, http.MethodGet, "/v1/support/agents/me", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("agent me: %d %s", rec.Code, rec.Body.String())
	}
	if got := csDecode[csAgent](t, rec); got.AgentID != "a1" || got.LastSeenAt == nil {
		t.Fatalf("agent me: %+v", got)
	}
	agentCtx := api.WithIdentity(context.Background(), api.Identity{TenantID: "t1", UserID: "a1"})
	if rec := csRequest(t, env, agentCtx, http.MethodGet, "/v1/support/agents/me", nil, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("agent context required: %d %s", rec.Code, rec.Body.String())
	}
}

func TestConcurrentAssignmentDoesNotDuplicate(t *testing.T) {
	env := setupCSSession(t)
	ctx := api.WithIdentity(context.Background(), api.Identity{TenantID: "t1", UserID: "u1"})
	session := createCSSession(t, env, ctx, map[string]any{"channel": "h5"}, nil)
	upsertAgent(t, env, "t1", "a1", AgentStatusOnline, []string{"deposit"}, 1)
	upsertAgent(t, env, "t1", "a2", AgentStatusOnline, []string{"deposit"}, 1)

	var wg sync.WaitGroup
	results := make([]error, 2)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, results[i] = env.store.AssignNext(context.Background(), "t1", session.ID, StrategyRoundRobin, time.Now())
		}(i)
	}
	wg.Wait()
	successes := 0
	for _, err := range results {
		if err == nil {
			successes++
		} else if err != ErrSessionConflict && err != ErrNoAgentAvailable {
			t.Fatalf("unexpected assignment error: %v", err)
		}
	}
	if successes != 1 {
		t.Fatalf("expected exactly one assignment, got %d (%v)", successes, results)
	}
	detail, err := env.store.GetSession(context.Background(), "t1", session.ID)
	if err != nil || detail.AgentID == nil {
		t.Fatalf("session lost agent: %+v %v", detail, err)
	}
	var active int
	if err := env.pool.QueryRow(context.Background(), `SELECT count(*) FROM support_sessions WHERE tenant_id='t1' AND agent_id=$1 AND status=2`, *detail.AgentID).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if active != 1 {
		t.Fatalf("active sessions = %d, want 1", active)
	}
}

func TestStaleHeartbeatReassignsWithoutLosingSession(t *testing.T) {
	env := setupCSSession(t)
	ctx := api.WithIdentity(context.Background(), api.Identity{TenantID: "t1", UserID: "u1"})
	upsertAgent(t, env, "t1", "a1", AgentStatusOnline, []string{"deposit"}, 5)
	session := createCSSession(t, env, ctx, map[string]any{"channel": "h5", "skill_group": "deposit"}, nil)
	if session.AgentID == nil || *session.AgentID != "a1" {
		t.Fatalf("initial agent: %+v", session)
	}
	upsertAgent(t, env, "t1", "a2", AgentStatusOnline, []string{"deposit"}, 5)
	if _, err := env.pool.Exec(context.Background(), `UPDATE support_agents SET last_seen_at=$1 WHERE tenant_id='t1' AND agent_id='a1'`, time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	count, err := env.store.ReassignStale(context.Background(), now, 60*time.Second)
	if err != nil || count != 1 {
		t.Fatalf("reassign stale: count=%d err=%v", count, err)
	}
	detail, err := env.store.GetSession(context.Background(), "t1", session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.AgentID == nil || *detail.AgentID != "a2" || detail.Status != SessionStatusActive {
		t.Fatalf("session not reassigned: %+v", detail)
	}
	if detail.TransferContext["reason"] != "heartbeat_timeout" || detail.TransferContext["from"] != "a1" {
		t.Fatalf("transfer context lost: %+v", detail.TransferContext)
	}
}

func TestTransferFailureRollsBackToOriginalAgent(t *testing.T) {
	env := setupCSSession(t)
	ctx := api.WithIdentity(context.Background(), api.Identity{TenantID: "t1", UserID: "u1"})
	upsertAgent(t, env, "t1", "a1", AgentStatusOnline, []string{"deposit"}, 5)
	session := createCSSession(t, env, ctx, map[string]any{"channel": "h5", "skill_group": "deposit"}, nil)
	_, err := env.store.TransferSession(context.Background(), "t1", session.ID, "a1", "missing", "deposit", "转专员", time.Now())
	if err == nil {
		t.Fatal("transfer to missing agent must fail")
	}
	detail, err := env.store.GetSession(context.Background(), "t1", session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.AgentID == nil || *detail.AgentID != "a1" || detail.Status != SessionStatusActive {
		t.Fatalf("original agent not preserved: %+v", detail)
	}
	upsertAgent(t, env, "t1", "a2", AgentStatusOnline, []string{"withdrawal"}, 5)
	agentCtx := WithAgentContext(context.Background(), "t1", "a1")
	rec := csRequest(t, env, agentCtx, http.MethodPost, "/v1/support/sessions/"+session.ID+"/transfer", map[string]any{
		"to_agent": "a2", "skill_group": "withdrawal", "context": "资金问题",
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("transfer route: %d %s", rec.Code, rec.Body.String())
	}
	transferred := csDecode[csSession](t, rec)
	if transferred.AgentID == nil || *transferred.AgentID != "a2" {
		t.Fatalf("transfer route did not move session: %+v", transferred)
	}
	otherCtx := WithAgentContext(context.Background(), "t1", "a3")
	if rec := csRequest(t, env, otherCtx, http.MethodPost, "/v1/support/sessions/"+session.ID+"/transfer", map[string]any{"to_agent": "a1"}, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("unassigned agent must be rejected: %d %s", rec.Code, rec.Body.String())
	}
}

func TestQueueEstimateAndExpiry(t *testing.T) {
	env := setupCSSession(t)
	ctx := api.WithIdentity(context.Background(), api.Identity{TenantID: "t1", UserID: "u1"})
	session := createCSSession(t, env, ctx, map[string]any{"channel": "h5", "skill_group": "deposit"}, nil)
	estimate, err := env.store.QueueEstimate(context.Background(), "t1", "deposit", time.Now())
	if err != nil || estimate != 600 {
		t.Fatalf("no-agent estimate: %d %v", estimate, err)
	}
	upsertAgent(t, env, "t1", "a1", AgentStatusOnline, []string{"deposit"}, 5)
	estimate, err = env.store.QueueEstimate(context.Background(), "t1", "deposit", time.Now())
	if err != nil || estimate != 120 {
		t.Fatalf("estimate with agent: %d %v", estimate, err)
	}
	if _, err := env.pool.Exec(context.Background(), `UPDATE support_sessions SET queued_at=$1 WHERE id=$2`, time.Now().Add(-11*time.Minute), session.ID); err != nil {
		t.Fatal(err)
	}
	count, err := env.store.ExpireQueued(context.Background(), time.Now())
	if err != nil || count != 1 {
		t.Fatalf("expire queued: %d %v", count, err)
	}
	detail, err := env.store.GetSession(context.Background(), "t1", session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Status != SessionStatusExpired {
		t.Fatalf("expired status = %d", detail.Status)
	}
	var auditCount int
	if err := env.pool.QueryRow(context.Background(), `SELECT count(*) FROM support_session_audit WHERE tenant_id='t1' AND action='queue_expired'`).Scan(&auditCount); err != nil {
		t.Fatal(err)
	}
	if auditCount != 1 {
		t.Fatalf("audit entries = %d, want 1", auditCount)
	}
}

func TestAssignRespectsConcurrencyLimitAndSkill(t *testing.T) {
	env := setupCSSession(t)
	upsertAgent(t, env, "t1", "general", AgentStatusOnline, []string{"other"}, 1)
	upsertAgent(t, env, "t1", "specialist", AgentStatusOnline, []string{"deposit"}, 1)
	assigned, err := env.store.AssignNext(context.Background(), "t1", "s-manual", StrategySkillMatch, time.Now())
	if err == nil || assigned != nil {
		t.Fatal("missing session must fail")
	}
	ctx := api.WithIdentity(context.Background(), api.Identity{TenantID: "t1", UserID: "u1"})
	first := createCSSession(t, env, ctx, map[string]any{"channel": "h5", "skill_group": "deposit"}, nil)
	if first.AgentID == nil || *first.AgentID != "specialist" {
		t.Fatalf("skill match: %+v", first)
	}
	second := createCSSession(t, env, ctx, map[string]any{"channel": "h5", "skill_group": "deposit"}, nil)
	if second.AgentID != nil || second.Status != SessionStatusQueued {
		t.Fatalf("max_sessions must cap assignment: %+v", second)
	}
	var count int
	if err := env.pool.QueryRow(context.Background(), `SELECT count(*) FROM support_sessions WHERE tenant_id='t1' AND status=2`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("active count = %d", count)
	}
	_ = pgx.ErrNoRows
}
