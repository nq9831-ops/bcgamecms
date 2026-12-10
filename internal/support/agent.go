package support

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

var (
	agentMaxSessionsDefault = 5
	agentMaxSessionsCap     = 20
	agentHeartbeatTimeout   = 2 * time.Minute
)

type agentUpsertRequest struct {
	Status      *int16   `json:"status"`
	SkillGroups []string `json:"skill_groups"`
	MaxSessions *int     `json:"max_sessions"`
}

func (s *Store) upsertAgentHandler(w http.ResponseWriter, r *http.Request) {
	identity, ok := AgentFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden", "agent identity required")
		return
	}
	var req agentUpsertRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	status := AgentStatusOnline
	if req.Status != nil {
		status = *req.Status
	}
	maxSessions := agentMaxSessionsDefault
	if req.MaxSessions != nil {
		maxSessions = *req.MaxSessions
	}
	agent, err := s.UpsertAgent(r.Context(), identity.TenantID, identity.AgentID, status, req.SkillGroups, maxSessions)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, agent)
}

func (s *Store) getAgentHandler(w http.ResponseWriter, r *http.Request) {
	identity, ok := AgentFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden", "agent identity required")
		return
	}
	agent, err := s.Agent(r.Context(), identity.TenantID, identity.AgentID)
	if errors.Is(err, ErrAgentNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "agent not found")
		return
	}
	if err != nil {
		s.databaseError(w, "get agent", err)
		return
	}
	writeJSON(w, http.StatusOK, agent)
}

func (s *Store) heartbeatHandler(w http.ResponseWriter, r *http.Request) {
	identity, ok := AgentFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden", "agent identity required")
		return
	}
	if err := s.AgentHeartbeat(r.Context(), identity.TenantID, identity.AgentID, time.Now()); err != nil {
		s.databaseError(w, "agent heartbeat", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Store) agentStatusHandler(w http.ResponseWriter, r *http.Request) {
	identity, ok := AgentFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden", "agent identity required")
		return
	}
	var req struct {
		Status *int16 `json:"status"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if req.Status == nil || *req.Status < AgentStatusOnline || *req.Status > AgentStatusOffline {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid agent status")
		return
	}
	if err := s.exec(r.Context(), `UPDATE `+s.table("support_agents")+`
		SET status = $1, last_seen_at = now() WHERE tenant_id = $2 AND agent_id = $3`,
		*req.Status, identity.TenantID, identity.AgentID); err != nil {
		s.databaseError(w, "agent status", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": *req.Status})
}

// UpsertAgent registers an agent with a bounded concurrency default of cs.agent.max_sessions.
func (s *Store) UpsertAgent(ctx context.Context, tenantID, agentID string, status int16, skillGroups []string, maxSessions int) (*Agent, error) {
	if strings.TrimSpace(tenantID) == "" || strings.TrimSpace(agentID) == "" {
		return nil, errInvalidInput
	}
	if status < AgentStatusOnline || status > AgentStatusOffline {
		return nil, errInvalidInput
	}
	if maxSessions < 0 {
		return nil, errInvalidInput
	}
	if maxSessions == 0 {
		maxSessions = agentMaxSessionsDefault
	}
	if maxSessions > agentMaxSessionsCap {
		return nil, errInvalidInput
	}
	tenantID, agentID = strings.TrimSpace(tenantID), strings.TrimSpace(agentID)
	if skillGroups == nil {
		skillGroups = []string{}
	}
	row := s.pool.QueryRow(ctx, `INSERT INTO `+s.table("support_agents")+`
		(tenant_id, agent_id, status, skill_groups, max_sessions, last_seen_at)
		VALUES ($1, $2, $3, $4, $5, now())
		ON CONFLICT (tenant_id, agent_id) DO UPDATE SET
		  status = EXCLUDED.status,
		  skill_groups = EXCLUDED.skill_groups,
		  max_sessions = EXCLUDED.max_sessions,
		  last_seen_at = coalesce(EXCLUDED.last_seen_at, support_agents.last_seen_at)
		RETURNING tenant_id, agent_id, status, skill_groups, max_sessions, last_seen_at`,
		tenantID, agentID, status, skillGroups, maxSessions)
	agent, err := scanAgent(row)
	if err != nil {
		return nil, err
	}
	count, err := s.ActiveAgentCount(ctx, tenantID, agentID)
	if err != nil {
		return nil, err
	}
	agent.ActiveSessions = count
	return agent, nil
}

// Agent returns one agent scoped by tenant.
func (s *Store) Agent(ctx context.Context, tenantID, agentID string) (*Agent, error) {
	agent, err := scanAgent(s.pool.QueryRow(ctx, `SELECT tenant_id, agent_id, status, skill_groups, max_sessions, last_seen_at
		FROM `+s.table("support_agents")+` WHERE tenant_id = $1 AND agent_id = $2`, tenantID, agentID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAgentNotFound
	}
	if err != nil {
		return nil, err
	}
	count, err := s.ActiveAgentCount(ctx, tenantID, agentID)
	if err != nil {
		return nil, err
	}
	agent.ActiveSessions = count
	return agent, nil
}

// AgentHeartbeat refreshes the agent's liveness timestamp.
func (s *Store) AgentHeartbeat(ctx context.Context, tenantID, agentID string, now time.Time) error {
	tag, err := s.poolExec(ctx, `UPDATE `+s.table("support_agents")+`
		SET last_seen_at = $1 WHERE tenant_id = $2 AND agent_id = $3`, now, tenantID, agentID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrAgentNotFound
	}
	return nil
}

// ActiveAgentCount counts sessions currently owned by an agent.
func (s *Store) ActiveAgentCount(ctx context.Context, tenantID, agentID string) (int, error) {
	var count int
	err := s.pool.QueryRow(ctx, `SELECT count(*)::int FROM `+s.table("support_sessions")+
		` WHERE tenant_id = $1 AND agent_id = $2 AND status IN ($3, $4)`,
		tenantID, agentID, int16(SessionStatusActive), int16(SessionStatusTransferring)).Scan(&count)
	return count, err
}

// AssignNext assigns a queued session atomically, so concurrent callers cannot double-assign it.
func (s *Store) AssignNext(ctx context.Context, tenantID, sessionID, strategy string, now time.Time) (*Session, error) {
	if strategy == "" {
		strategy = StrategySkillMatch
	}
	if !validStrategy(strategy) {
		return nil, errInvalidInput
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var currentAgent *string
	var status int16
	var skillGroup *string
	if err := tx.QueryRow(ctx, `SELECT agent_id, status, skill_group FROM `+s.table("support_sessions")+
		` WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL FOR UPDATE`, tenantID, sessionID).Scan(&currentAgent, &status, &skillGroup); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrSessionNotFound
		}
		return nil, err
	}
	if currentAgent != nil && (status == SessionStatusActive || status == SessionStatusTransferring) {
		return nil, ErrSessionConflict
	}
	agent, err := pickAgent(ctx, tx, s, tenantID, stringValue(skillGroup), strategy, "", now)
	if errors.Is(err, ErrNoAgentAvailable) {
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	if err := s.assignInTx(ctx, tx, tenantID, sessionID, agent, nil, ActorSystem, "system", "auto_assignment", now); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.GetSession(ctx, tenantID, sessionID)
}

func validStrategy(strategy string) bool {
	switch strategy {
	case StrategyRoundRobin, StrategyLeastSessions, StrategySkillMatch:
		return true
	default:
		return false
	}
}

type assignedAgent struct {
	agentID     string
	skillGroups []string
	maxSessions int
}

func pickAgent(ctx context.Context, tx pgx.Tx, s *Store, tenantID, skillGroup, strategy, excludeAgent string, now time.Time) (*assignedAgent, error) {
	load := `(SELECT count(*)::int FROM ` + s.table("support_sessions") + ` s2
		WHERE s2.tenant_id = a.tenant_id AND s2.agent_id = a.agent_id
		  AND s2.status IN ($3, $4))`
	query := `SELECT a.agent_id, a.skill_groups, a.max_sessions FROM ` + s.table("support_agents") + ` a
		WHERE a.tenant_id = $1 AND a.status = $2
		  AND (a.last_seen_at IS NULL OR a.last_seen_at > $5)
		  AND ($6 = '' OR $6 = ANY(a.skill_groups))
		  AND ($7 = '' OR a.agent_id <> $7)
		  AND ` + load + ` < a.max_sessions
		ORDER BY CASE WHEN $8 = 'least_sessions' THEN ` + load + ` ELSE 0 END ASC,
		         a.last_assigned_at ASC NULLS FIRST,
		         a.agent_id ASC
		FOR UPDATE OF a SKIP LOCKED LIMIT 1`
	var agent assignedAgent
	err := tx.QueryRow(ctx, query, tenantID, int16(AgentStatusOnline),
		int16(SessionStatusActive), int16(SessionStatusTransferring),
		now.Add(-agentHeartbeatTimeout), skillGroup, excludeAgent, strategy).Scan(
		&agent.agentID, &agent.skillGroups, &agent.maxSessions)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNoAgentAvailable
	}
	if err != nil {
		return nil, err
	}
	return &agent, nil
}

func (s *Store) assignInTx(ctx context.Context, tx pgx.Tx, tenantID, sessionID string, agent *assignedAgent, contextData map[string]any, actorType int16, actorID, action string, now time.Time) error {
	if contextData == nil {
		contextData = map[string]any{}
	}
	contextData["to"] = agent.agentID
	contextData["at"] = now.UTC().Format(time.RFC3339Nano)
	payload, err := json.Marshal(contextData)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE `+s.table("support_sessions")+`
		SET agent_id = $1, status = $2, started_at = coalesce(started_at, now()),
		    last_assigned_at = now(), transfer_context = $3::jsonb
		WHERE tenant_id = $4 AND id = $5`, agent.agentID, int16(SessionStatusActive), string(payload), tenantID, sessionID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE `+s.table("support_agents")+`
		SET last_assigned_at = now() WHERE tenant_id = $1 AND agent_id = $2`, tenantID, agent.agentID); err != nil {
		return err
	}
	return s.auditTx(ctx, tx, tenantID, sessionID, actorType, actorID, action, map[string]any{
		"agent_id": agent.agentID,
	})
}

// ReassignStale moves sessions away from agents whose heartbeat has expired.
func (s *Store) ReassignStale(ctx context.Context, now time.Time, timeout time.Duration) (int, error) {
	rows, err := s.pool.Query(ctx, `SELECT s.id, s.tenant_id, s.skill_group, s.agent_id
		FROM `+s.table("support_sessions")+` s
		JOIN `+s.table("support_agents")+` a ON a.tenant_id = s.tenant_id AND a.agent_id = s.agent_id
		WHERE s.tenant_id = a.tenant_id AND s.status IN ($1, $2)
		  AND a.last_seen_at < $3 AND s.deleted_at IS NULL`,
		int16(SessionStatusActive), int16(SessionStatusTransferring), now.Add(-timeout))
	if err != nil {
		return 0, err
	}
	type staleSession struct {
		id, tenant, agent string
		skill             *string
	}
	stale := make([]staleSession, 0)
	for rows.Next() {
		var item staleSession
		var agentID *string
		if err := rows.Scan(&item.id, &item.tenant, &item.skill, &agentID); err != nil {
			rows.Close()
			return 0, err
		}
		item.agent = stringValue(agentID)
		stale = append(stale, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	moved := 0
	for _, item := range stale {
		ok, err := s.reassignOne(ctx, item.tenant, item.id, item.agent, stringValue(item.skill), now)
		if err != nil {
			return moved, err
		}
		if ok {
			moved++
		}
	}
	return moved, nil
}

func (s *Store) reassignOne(ctx context.Context, tenantID, sessionID, oldAgent, skillGroup string, now time.Time) (bool, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var current *string
	var status int16
	if err := tx.QueryRow(ctx, `SELECT agent_id, status FROM `+s.table("support_sessions")+
		` WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL FOR UPDATE`, tenantID, sessionID).Scan(&current, &status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if stringValue(current) != oldAgent || (status != SessionStatusActive && status != SessionStatusTransferring) {
		return false, nil
	}
	contextData := map[string]any{"reason": "heartbeat_timeout", "from": oldAgent}
	agent, err := pickAgent(ctx, tx, s, tenantID, skillGroup, StrategyLeastSessions, oldAgent, now)
	if err == nil {
		contextData["to"] = agent.agentID
		contextData["at"] = now.UTC().Format(time.RFC3339Nano)
		payload, err := json.Marshal(contextData)
		if err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `UPDATE `+s.table("support_sessions")+`
			SET agent_id = $1, status = $2, last_assigned_at = now(), transfer_context = $3::jsonb
			WHERE tenant_id = $4 AND id = $5`, agent.agentID, int16(SessionStatusActive), string(payload), tenantID, sessionID); err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `UPDATE `+s.table("support_agents")+`
			SET last_assigned_at = now() WHERE tenant_id = $1 AND agent_id = $2`, tenantID, agent.agentID); err != nil {
			return false, err
		}
	} else if errors.Is(err, ErrNoAgentAvailable) {
		payload, err := json.Marshal(contextData)
		if err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `UPDATE `+s.table("support_sessions")+`
			SET agent_id = NULL, status = $1, transfer_context = $2::jsonb
			WHERE tenant_id = $3 AND id = $4`, int16(SessionStatusQueued), string(payload), tenantID, sessionID); err != nil {
			return false, err
		}
	} else {
		return false, err
	}
	if err := s.auditTx(ctx, tx, tenantID, sessionID, ActorSystem, "system", "reassigned_stale", contextData); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// TransferSession moves an assigned session to another agent or skill group.
// Any failure rolls back and leaves the original assignment intact.
func (s *Store) TransferSession(ctx context.Context, tenantID, sessionID, fromAgent, toAgent, skillGroup, note string, now time.Time) (*Session, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var current *string
	var status int16
	var currentSkill *string
	if err := tx.QueryRow(ctx, `SELECT agent_id, status, skill_group FROM `+s.table("support_sessions")+
		` WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL FOR UPDATE`, tenantID, sessionID).Scan(&current, &status, &currentSkill); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrSessionNotFound
		}
		return nil, err
	}
	if fromAgent != "" && stringValue(current) != fromAgent {
		return nil, ErrUnauthorized
	}
	if status != SessionStatusActive && status != SessionStatusTransferring {
		return nil, ErrSessionConflict
	}
	group := skillGroup
	if group == "" {
		group = stringValue(currentSkill)
	}
	var agent *assignedAgent
	if toAgent != "" {
		agent = &assignedAgent{agentID: toAgent, skillGroups: []string{group}}
		var online int16
		err := tx.QueryRow(ctx, `SELECT status FROM `+s.table("support_agents")+
			` WHERE tenant_id = $1 AND agent_id = $2 FOR UPDATE`, tenantID, toAgent).Scan(&online)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrAgentNotFound
		}
		if err != nil {
			return nil, err
		}
		if online != AgentStatusOnline {
			return nil, ErrNoAgentAvailable
		}
		count, err := s.activeCountTx(ctx, tx, tenantID, toAgent)
		if err != nil {
			return nil, err
		}
		var max int
		if err := tx.QueryRow(ctx, `SELECT max_sessions FROM `+s.table("support_agents")+
			` WHERE tenant_id = $1 AND agent_id = $2`, tenantID, toAgent).Scan(&max); err != nil {
			return nil, err
		}
		if count >= max {
			return nil, ErrNoAgentAvailable
		}
		if group != "" {
			var matched bool
			if err := tx.QueryRow(ctx, `SELECT $1 = ANY(skill_groups) FROM `+s.table("support_agents")+
				` WHERE tenant_id = $2 AND agent_id = $3`, group, tenantID, toAgent).Scan(&matched); err != nil {
				return nil, err
			}
			if !matched {
				return nil, ErrNoAgentAvailable
			}
		}
	} else {
		agent, err = pickAgent(ctx, tx, s, tenantID, group, StrategySkillMatch, fromAgent, now)
		if err != nil {
			return nil, err
		}
		if group == "" && len(agent.skillGroups) > 0 {
			group = agent.skillGroups[0]
		}
	}
	contextData := map[string]any{
		"reason": "manual_transfer", "from": stringValue(current), "to": agent.agentID,
		"note": note, "at": now.UTC().Format(time.RFC3339Nano),
	}
	if err := s.assignInTx(ctx, tx, tenantID, sessionID, agent, contextData, ActorAgent, fromAgent, "session_transferred", now); err != nil {
		return nil, err
	}
	if group != "" {
		if _, err := tx.Exec(ctx, `UPDATE `+s.table("support_sessions")+`
			SET skill_group = $1 WHERE tenant_id = $2 AND id = $3`, group, tenantID, sessionID); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.GetSession(ctx, tenantID, sessionID)
}

func (s *Store) activeCountTx(ctx context.Context, tx pgx.Tx, tenantID, agentID string) (int, error) {
	var count int
	err := tx.QueryRow(ctx, `SELECT count(*)::int FROM `+s.table("support_sessions")+
		` WHERE tenant_id = $1 AND agent_id = $2 AND status IN ($3, $4)`,
		tenantID, agentID, int16(SessionStatusActive), int16(SessionStatusTransferring)).Scan(&count)
	return count, err
}

func (s *Store) transferSessionHandler(w http.ResponseWriter, r *http.Request) {
	identity, ok := AgentFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden", "agent identity required")
		return
	}
	session, err := s.GetSession(r.Context(), identity.TenantID, r.PathValue("id"))
	if errors.Is(err, ErrSessionNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "session not found")
		return
	}
	if err != nil {
		s.databaseError(w, "get session", err)
		return
	}
	if session.AgentID == nil || *session.AgentID != identity.AgentID {
		writeError(w, http.StatusForbidden, "forbidden", "only the assigned agent may transfer")
		return
	}
	var req struct {
		ToAgent    string `json:"to_agent"`
		SkillGroup string `json:"skill_group"`
		Context    string `json:"context"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	updated, err := s.TransferSession(r.Context(), identity.TenantID, session.ID, identity.AgentID, req.ToAgent, req.SkillGroup, req.Context, time.Now())
	if errors.Is(err, ErrAgentNotFound) || errors.Is(err, ErrNoAgentAvailable) {
		writeError(w, http.StatusConflict, "state_conflict", err.Error())
		return
	}
	if err != nil {
		s.databaseError(w, "transfer session", err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func scanAgent(row rowScanner) (*Agent, error) {
	var agent Agent
	var groups []string
	var lastSeen *time.Time
	if err := row.Scan(&agent.TenantID, &agent.AgentID, &agent.Status, &groups, &agent.MaxSessions, &lastSeen); err != nil {
		return nil, err
	}
	agent.SkillGroups, agent.LastSeenAt = groups, lastSeen
	return &agent, nil
}
