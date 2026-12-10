package support

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

var (
	sseHeartbeatInterval      = 15 * time.Second
	ssePollInterval           = 1 * time.Second
	sseResumeWindow           = 5 * time.Minute
	sseMaxEventsPerConnection = 1000
	sseMaxConcurrentPerUser   = 3
)

var sseState = struct {
	sync.Mutex
	active map[string]int
}{active: make(map[string]int)}

func (s *Store) serveSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal_error", "streaming unsupported")
		return
	}
	tenantID := sessionScopeTenant(r)
	if tenantID == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "identity required")
		return
	}
	session, err := s.GetSession(r.Context(), tenantID, r.PathValue("id"))
	if errors.Is(err, ErrSessionNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "session not found")
		return
	}
	if err != nil {
		s.databaseError(w, "get SSE session", err)
		return
	}
	identity, authorized := s.authorizeSession(r, session)
	if !authorized {
		writeError(w, http.StatusForbidden, "forbidden", "session access denied")
		return
	}
	afterSeq, err := parseSSECursor(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if err := s.CheckSSEResume(r.Context(), tenantID, session.ID, afterSeq, time.Now()); err != nil {
		if errors.Is(err, ErrSSEGone) {
			writeError(w, http.StatusGone, "resume_window_expired", "resume window expired; reload the full session")
			return
		}
		s.databaseError(w, "check SSE resume", err)
		return
	}
	key := sseIdentityKey(tenantID, identity)
	if !acquireSSE(key) {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many concurrent event streams")
		return
	}
	defer releaseSSE(key)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	heartbeat := time.NewTicker(sseHeartbeatInterval)
	poll := time.NewTicker(ssePollInterval)
	defer heartbeat.Stop()
	defer poll.Stop()
	sent := 0
	for {
		messages, err := s.SSEBacklog(r.Context(), tenantID, session.ID, afterSeq, 200)
		if err != nil {
			return
		}
		if len(messages) > 0 {
			for _, msg := range messages {
				payload, err := json.Marshal(publicMessage(&msg))
				if err != nil {
					return
				}
				if _, err := fmt.Fprintf(w, "id: %d\nevent: message\ndata: %s\n\n", msg.ID, payload); err != nil {
					return
				}
				afterSeq = msg.ID
				sent++
				if sent >= sseMaxEventsPerConnection {
					return
				}
			}
			flusher.Flush()
		}
		select {
		case <-r.Context().Done():
			return
		case <-poll.C:
			continue
		case <-heartbeat.C:
			if _, err := io.WriteString(w, ": keep-alive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func parseSSECursor(r *http.Request) (int64, error) {
	raw := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	if raw == "" {
		raw = strings.TrimSpace(r.URL.Query().Get("after_seq"))
	}
	if raw == "" {
		return 0, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 {
		return 0, errors.New("invalid event cursor")
	}
	return value, nil
}

// CheckSSEResume enforces the five-minute replay window.
func (s *Store) CheckSSEResume(ctx context.Context, tenantID, sessionID string, afterSeq int64, now time.Time) error {
	if afterSeq <= 0 {
		return nil
	}
	var createdAt time.Time
	err := s.pool.QueryRow(ctx, `SELECT created_at FROM `+s.table("support_messages")+
		` WHERE tenant_id = $1 AND session_id = $2 AND id = $3`, tenantID, sessionID, afterSeq).Scan(&createdAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrSSEGone
	}
	if err != nil {
		return err
	}
	if now.Sub(createdAt) > sseResumeWindow {
		return ErrSSEGone
	}
	return nil
}

// SSEBacklog returns messages after a cursor for disconnected clients.
func (s *Store) SSEBacklog(ctx context.Context, tenantID, sessionID string, afterSeq int64, limit int) ([]ChatMessage, error) {
	if limit < 1 || limit > 500 {
		limit = 200
	}
	rows, err := s.pool.Query(ctx, `SELECT id, session_id, sender_type, sender_id, content_type, content, file_id, created_at
		FROM `+s.table("support_messages")+`
		WHERE tenant_id = $1 AND session_id = $2 AND id > $3 ORDER BY id ASC LIMIT $4`,
		tenantID, sessionID, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	messages := make([]ChatMessage, 0)
	for rows.Next() {
		msg, err := scanChatMessage(rows)
		if err != nil {
			return nil, err
		}
		messages = append(messages, *msg)
	}
	return messages, rows.Err()
}

func sseIdentityKey(tenantID string, identity sessionIdentity) string {
	actor := identity.agentID
	if actor == "" {
		actor = identity.userID
	}
	if actor == "" {
		actor = identity.guest
	}
	return tenantID + "|" + actor
}

func acquireSSE(key string) bool {
	sseState.Lock()
	defer sseState.Unlock()
	if sseState.active[key] >= sseMaxConcurrentPerUser {
		return false
	}
	sseState.active[key]++
	return true
}

func releaseSSE(key string) {
	sseState.Lock()
	defer sseState.Unlock()
	if sseState.active[key] <= 1 {
		delete(sseState.active, key)
		return
	}
	sseState.active[key]--
}
