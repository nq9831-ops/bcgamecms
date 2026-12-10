package support

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"

	"bcgame/internal/api"
)

var (
	attachmentMaxBytes int64 = 10 << 20
	sessionRetention         = 3 * 365 * 24 * time.Hour
)

var allowedAttachmentMIME = map[string]bool{
	"image/png":       true,
	"image/jpeg":      true,
	"image/webp":      true,
	"application/pdf": true,
	"text/plain":      true,
}

const sessionColumns = `id, tenant_id, user_id, guest_token, channel, skill_group, agent_id,
 status, queued_at, started_at, ended_at, rating, rating_tags,
 escalated_at IS NOT NULL, needs_qa, transfer_context`

// RegisterSupportRoutes registers the W60 CS session endpoints on a dedicated mux.
// The gateway must call this in addition to W61's RegisterRoutes.
func (s *Store) RegisterSupportRoutes(mux *http.ServeMux) {
	guard := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			query := r.URL.Query()
			if query.Has("user_id") || query.Has("agent_id") || query.Has("tenant_id") {
				writeError(w, http.StatusBadRequest, "invalid_request", "identity must come from context, not query parameters")
				return
			}
			next(w, r)
		}
	}
	routes := map[string]http.HandlerFunc{
		"POST /v1/support/sessions":                           s.createSessionHandler,
		"GET /v1/support/sessions":                            s.listSessionsHandler,
		"GET /v1/support/sessions/{id}":                       s.getSessionHandler,
		"DELETE /v1/support/sessions/{id}":                    s.deleteSessionHandler,
		"POST /v1/support/sessions/{id}/messages":             s.postMessageHandler,
		"GET /v1/support/sessions/{id}/attachments/{file...}": s.getAttachmentHandler,
		"GET /v1/support/sessions/{id}/events":                s.serveSSE,
		"POST /v1/support/sessions/{id}/rating":               s.rateSessionHandler,
		"POST /v1/support/sessions/{id}/transfer":             s.transferSessionHandler,
		"POST /v1/support/sessions/{id}/false-positive":       s.markFalsePositiveHandler,
		"GET /v1/support/sessions/{id}/alerts":                s.listAlertsHandler,
		"GET /v1/support/sessions/{id}/ticket-request":        s.getTicketRequestHandler,
		"POST /v1/support/sessions/{id}/expire":               s.expireSessionHandler,
		"POST /v1/support/agents/me":                          s.upsertAgentHandler,
		"GET /v1/support/agents/me":                           s.getAgentHandler,
		"POST /v1/support/agents/me/heartbeat":                s.heartbeatHandler,
		"POST /v1/support/agents/me/status":                   s.agentStatusHandler,
		"GET /v1/support/queue/estimate":                      s.queueEstimateHandler,
		"POST /v1/support/quick-replies":                      s.createQuickReplyHandler,
		"GET /v1/support/quick-replies":                       s.listQuickRepliesHandler,
		"POST /v1/support/quick-replies/{id}/render":          s.renderQuickReplyHandler,
	}
	for pattern, handler := range routes {
		mux.HandleFunc(pattern, guard(handler))
	}
}

type createSessionRequest struct {
	TenantID   string `json:"tenant_id"`
	UserID     string `json:"user_id"`
	Channel    string `json:"channel"`
	SkillGroup string `json:"skill_group"`
	Message    string `json:"message"`
}

func (s *Store) createSessionHandler(w http.ResponseWriter, r *http.Request) {
	var req createSessionRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	id, err := identityForRequest(r, req.TenantID)
	if errors.Is(err, ErrUnauthorized) {
		writeError(w, http.StatusUnauthorized, "unauthorized", "identity required")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if !validSupportChannel(req.Channel) {
		writeError(w, http.StatusBadRequest, "invalid_request", "channel must be h5, app or im")
		return
	}
	userID := ""
	if id.userID != "" {
		userID = id.userID
	}
	session, err := s.CreateSession(r.Context(), id.tenantID, userID, req.Channel, req.SkillGroup, req.Message)
	if err != nil {
		s.databaseError(w, "create session", err)
		return
	}
	if id.userID == "" && id.agentID == "" && session.GuestToken != "" {
		id.guest = session.GuestToken
	}
	writeJSON(w, http.StatusCreated, publicSession(session, id))
}

// CreateSession inserts a session, stores the optional first message and tries assignment.
func (s *Store) CreateSession(ctx context.Context, tenantID, userID, channel, skillGroup, firstMessage string) (*Session, error) {
	if strings.TrimSpace(tenantID) == "" || !validSupportChannel(channel) {
		return nil, errInvalidInput
	}
	tenantID = strings.TrimSpace(tenantID)
	var user *string
	var guestToken *string
	sender := ""
	if userID != "" {
		user = &userID
		sender = userID
	} else {
		token := tenantID + "." + ulid.Make().String()
		guestToken = &token
		sender = token
	}
	var skill *string
	if strings.TrimSpace(skillGroup) != "" {
		group := strings.TrimSpace(skillGroup)
		skill = &group
	}
	id := ulid.Make().String()
	row := s.pool.QueryRow(ctx, `INSERT INTO `+s.table("support_sessions")+`
		(id, tenant_id, user_id, guest_token, channel, skill_group, status, queued_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, now()) RETURNING `+sessionColumns,
		id, tenantID, user, guestToken, channel, skill, int16(SessionStatusQueued))
	if _, err := scanSession(row); err != nil {
		return nil, err
	}
	if err := s.audit(ctx, nil, tenantID, id, actorForIdentity(sessionIdentity{tenantID: tenantID, userID: userID, guest: stringValue(guestToken)}), actorIDForIdentity(sessionIdentity{tenantID: tenantID, userID: userID, guest: stringValue(guestToken)}), "session_created", map[string]any{
		"channel": channel, "skill_group": skillGroup, "guest": userID == "",
	}); err != nil {
		return nil, err
	}
	if firstMessage != "" {
		if _, _, err := s.AppendChatMessage(ctx, tenantID, id, SenderUser, sender, "text/plain", firstMessage, ""); err != nil {
			return nil, err
		}
	}
	if _, err := s.AssignNext(ctx, tenantID, id, StrategySkillMatch, time.Now()); err != nil && !errors.Is(err, ErrNoAgentAvailable) && !errors.Is(err, ErrSessionConflict) {
		return nil, err
	}
	refreshed, err := s.GetSession(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	return refreshed, nil
}

func validSupportChannel(channel string) bool {
	switch channel {
	case "h5", "app", "im":
		return true
	default:
		return false
	}
}

func (s *Store) getSessionHandler(w http.ResponseWriter, r *http.Request) {
	session, err := s.GetSession(r.Context(), sessionScopeTenant(r), r.PathValue("id"))
	if errors.Is(err, ErrSessionNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "session not found")
		return
	}
	if err != nil {
		s.databaseError(w, "get session", err)
		return
	}
	identity, ok := s.authorizeSession(r, session)
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden", "session access denied")
		return
	}
	writeJSON(w, http.StatusOK, publicSession(session, identity))
}

// GetSession returns a non-deleted session scoped by tenant.
func (s *Store) GetSession(ctx context.Context, tenantID, sessionID string) (*Session, error) {
	if tenantID == "" || sessionID == "" {
		return nil, ErrSessionNotFound
	}
	session, err := scanSession(s.pool.QueryRow(ctx, `SELECT `+sessionColumns+` FROM `+s.table("support_sessions")+
		` WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL`, tenantID, sessionID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrSessionNotFound
	}
	if err != nil {
		return nil, err
	}
	s.withEstimate(ctx, session)
	return session, nil
}

func (s *Store) withEstimate(ctx context.Context, session *Session) {
	if session.Status != SessionStatusQueued {
		return
	}
	estimate, err := s.QueueEstimate(ctx, session.TenantID, stringValue(session.SkillGroup), time.Now())
	if err == nil {
		session.QueueEstimateSec = estimate
	}
}

func (s *Store) listSessionsHandler(w http.ResponseWriter, r *http.Request) {
	id, err := identityForRequest(r, "")
	if err != nil || (id.userID == "" && id.guest == "") {
		writeError(w, http.StatusUnauthorized, "unauthorized", "user identity required")
		return
	}
	where := `tenant_id = $1 AND deleted_at IS NULL AND queued_at >= $2`
	args := []any{id.tenantID, time.Now().Add(-sessionRetention)}
	if id.userID != "" {
		where += ` AND user_id = $3`
		args = append(args, id.userID)
	} else {
		where += ` AND guest_token = $3`
		args = append(args, id.guest)
	}
	rows, err := s.pool.Query(r.Context(), `SELECT `+sessionColumns+` FROM `+s.table("support_sessions")+
		` WHERE `+where+` ORDER BY queued_at DESC LIMIT 200`, args...)
	if err != nil {
		s.databaseError(w, "list sessions", err)
		return
	}
	defer rows.Close()
	items := make([]Session, 0)
	for rows.Next() {
		item, err := scanSession(rows)
		if err != nil {
			s.databaseError(w, "scan session", err)
			return
		}
		s.withEstimate(r.Context(), item)
		items = append(items, *publicSession(item, id))
	}
	if err := rows.Err(); err != nil {
		s.databaseError(w, "list sessions", err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Items []Session `json:"items"`
	}{Items: items})
}

func (s *Store) deleteSessionHandler(w http.ResponseWriter, r *http.Request) {
	session, err := s.GetSession(r.Context(), sessionScopeTenant(r), r.PathValue("id"))
	if errors.Is(err, ErrSessionNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "session not found")
		return
	}
	if err != nil {
		s.databaseError(w, "get session", err)
		return
	}
	id, ok := s.authorizeSession(r, session)
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden", "session access denied")
		return
	}
	if err := s.SoftDeleteSession(r.Context(), id.tenantID, session.ID, id); err != nil {
		s.databaseError(w, "soft delete session", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

// SoftDeleteSession hides a session from history without removing retained records.
func (s *Store) SoftDeleteSession(ctx context.Context, tenantID, sessionID string, actor sessionIdentity) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE `+s.table("support_sessions")+` SET deleted_at = now()
		WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL`, tenantID, sessionID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrSessionNotFound
	}
	if err := s.auditTx(ctx, tx, tenantID, sessionID, actorForIdentity(actor), actorIDForIdentity(actor), "session_soft_deleted", nil); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type chatMessageRequest struct {
	ContentType string `json:"content_type"`
	Content     string `json:"content"`
	Attachment  *struct {
		Mime       string `json:"mime"`
		Filename   string `json:"filename"`
		DataBase64 string `json:"data_base64"`
	} `json:"attachment"`
}

func (s *Store) postMessageHandler(w http.ResponseWriter, r *http.Request) {
	session, err := s.GetSession(r.Context(), sessionScopeTenant(r), r.PathValue("id"))
	if errors.Is(err, ErrSessionNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "session not found")
		return
	}
	if err != nil {
		s.databaseError(w, "get session", err)
		return
	}
	identity, ok := s.authorizeSession(r, session)
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden", "session access denied")
		return
	}
	var req chatMessageRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if identity.guest != "" && (req.Attachment != nil || req.ContentType != "text/plain") {
		writeError(w, http.StatusForbidden, "forbidden", "guest sessions only support text messages")
		return
	}
	senderType := SenderUser
	senderID := ""
	switch {
	case identity.agentID != "":
		senderType, senderID = SenderAgent, identity.agentID
	case identity.userID != "":
		senderID = identity.userID
	default:
		senderID = identity.guest
	}
	contentType := strings.TrimSpace(req.ContentType)
	fileID := ""
	if req.Attachment != nil {
		fs := s.fileStore()
		if fs == nil {
			writeError(w, http.StatusServiceUnavailable, "filestore_unavailable", "attachment storage is not configured")
			return
		}
		if !allowedAttachmentMIME[req.Attachment.Mime] {
			writeError(w, http.StatusBadRequest, "invalid_request", "unsupported attachment mime")
			return
		}
		data, err := base64.StdEncoding.DecodeString(req.Attachment.DataBase64)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "invalid attachment data")
			return
		}
		if int64(len(data)) > attachmentMaxBytes {
			writeError(w, http.StatusBadRequest, "invalid_request", "attachment exceeds 10 MiB")
			return
		}
		sniffed := http.DetectContentType(data)
		if !strings.HasPrefix(sniffed, req.Attachment.Mime) && !(req.Attachment.Mime == "image/webp" && strings.HasPrefix(sniffed, "RIFF")) {
			writeError(w, http.StatusBadRequest, "invalid_request", "attachment content does not match mime")
			return
		}
		contentType = req.Attachment.Mime
		fileID, err = fs.Save(r.Context(), identity.tenantID, "support_sessions", req.Attachment.Mime, data, req.Attachment.Mime)
		if err != nil {
			s.databaseError(w, "save attachment", err)
			return
		}
	}
	msg, _, err := s.AppendChatMessage(r.Context(), identity.tenantID, session.ID, senderType, senderID, contentType, req.Content, fileID)
	if errors.Is(err, ErrSessionConflict) {
		writeError(w, http.StatusConflict, "state_conflict", err.Error())
		return
	}
	if err != nil {
		s.databaseError(w, "append message", err)
		return
	}
	writeJSON(w, http.StatusCreated, publicMessage(msg))
}

// AppendChatMessage stores a message and evaluates risk rules in the same transaction.
func (s *Store) AppendChatMessage(ctx context.Context, tenantID, sessionID string, senderType int16, senderID, contentType, content, fileID string) (*ChatMessage, []SensitiveHit, error) {
	if senderType < SenderUser || senderType > SenderSystem || contentType == "" {
		return nil, nil, errInvalidInput
	}
	if len(content) > 10000 || len(fileID) > 512 {
		return nil, nil, errInvalidInput
	}
	if (contentType == "text/plain" && strings.TrimSpace(content) == "") || (contentType != "text/plain" && fileID == "") {
		return nil, nil, errInvalidInput
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback(ctx)
	var status int16
	if err := tx.QueryRow(ctx, `SELECT status FROM `+s.table("support_sessions")+
		` WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL FOR UPDATE`, tenantID, sessionID).Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, ErrSessionNotFound
		}
		return nil, nil, err
	}
	if status == SessionStatusClosed || status == SessionStatusExpired {
		return nil, nil, ErrSessionConflict
	}
	var sender any
	if senderID != "" {
		sender = senderID
	}
	row := tx.QueryRow(ctx, `INSERT INTO `+s.table("support_messages")+`
		(tenant_id, session_id, sender_type, sender_id, content_type, content, file_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id, session_id, sender_type, sender_id, content_type, content, file_id, created_at`,
		tenantID, sessionID, senderType, sender, contentType, content, fileID)
	msg, err := scanChatMessage(row)
	if err != nil {
		return nil, nil, err
	}
	hits := AnalyzeMessage(content)
	actor := sessionIdentity{tenantID: tenantID}
	if senderType == SenderAgent {
		actor.tenantID, actor.agentID = tenantID, senderID
	} else if senderType == SenderUser {
		actor.tenantID, actor.userID = tenantID, senderID
	}
	if len(hits) > 0 {
		for _, hit := range hits {
			kind := hit.Kind
			detail := "自动升级"
			if kind == "social_engineering" {
				detail = "防社工告警"
			}
			if _, err := tx.Exec(ctx, `INSERT INTO `+s.table("support_session_alerts")+`
				(tenant_id, session_id, message_id, kind, keyword, severity, detail)
				VALUES ($1, $2, $3, $4, $5, $6, $7)`,
				tenantID, sessionID, msg.ID, kind, hit.Keyword, int16(2), detail); err != nil {
				return nil, nil, err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE `+s.table("support_sessions")+
			` SET escalated_at = coalesce(escalated_at, now()) WHERE tenant_id = $1 AND id = $2`, tenantID, sessionID); err != nil {
			return nil, nil, err
		}
	}
	if err := s.auditTx(ctx, tx, tenantID, sessionID, actorForIdentity(actor), actorIDForIdentity(actor), "message_sent", map[string]any{
		"message_id": msg.ID, "content_type": contentType, "risks": len(hits),
	}); err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	msg.Risks = hits
	return msg, hits, nil
}

func publicMessage(msg *ChatMessage) *ChatMessage {
	out := *msg
	if msg.FileID != "" {
		out.PreviewURL = "/v1/support/sessions/" + msg.SessionID + "/attachments/" + msg.FileID
	}
	return &out
}

func (s *Store) getAttachmentHandler(w http.ResponseWriter, r *http.Request) {
	session, err := s.GetSession(r.Context(), sessionScopeTenant(r), r.PathValue("id"))
	if errors.Is(err, ErrSessionNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "session not found")
		return
	}
	if err != nil {
		s.databaseError(w, "get session", err)
		return
	}
	if _, ok := s.authorizeSession(r, session); !ok {
		writeError(w, http.StatusForbidden, "forbidden", "session access denied")
		return
	}
	fileID := r.PathValue("file")
	var contentType string
	if err := s.pool.QueryRow(r.Context(), `SELECT content_type FROM `+s.table("support_messages")+
		` WHERE tenant_id = $1 AND session_id = $2 AND file_id = $3 ORDER BY id DESC LIMIT 1`,
		session.TenantID, session.ID, fileID).Scan(&contentType); err != nil {
		writeError(w, http.StatusNotFound, "not_found", "attachment not found")
		return
	}
	fs := s.fileStore()
	if fs == nil {
		writeError(w, http.StatusServiceUnavailable, "filestore_unavailable", "attachment storage is not configured")
		return
	}
	reader, err := fs.Open(r.Context(), fileID)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "attachment not found")
		return
	}
	defer reader.Close()
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, reader); err != nil {
		// Headers are already committed; the client sees a truncated response.
		return
	}
}

type ratingRequest struct {
	Rating *int16   `json:"rating"`
	Tags   []string `json:"tags"`
}

func (s *Store) rateSessionHandler(w http.ResponseWriter, r *http.Request) {
	session, err := s.GetSession(r.Context(), sessionScopeTenant(r), r.PathValue("id"))
	if errors.Is(err, ErrSessionNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "session not found")
		return
	}
	if err != nil {
		s.databaseError(w, "get session", err)
		return
	}
	identity, ok := s.authorizeSession(r, session)
	if !ok || (identity.userID == "" && identity.guest == "") {
		writeError(w, http.StatusForbidden, "forbidden", "only the session owner can rate")
		return
	}
	var req ratingRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if req.Rating == nil || *req.Rating < 1 || *req.Rating > 5 || len(req.Tags) > 10 {
		writeError(w, http.StatusBadRequest, "invalid_request", "rating must be 1..5 with at most 10 tags")
		return
	}
	if err := s.RateSession(r.Context(), identity.tenantID, session.ID, *req.Rating, req.Tags, identity); err != nil {
		s.databaseError(w, "rate session", err)
		return
	}
	refreshed, err := s.GetSession(r.Context(), identity.tenantID, session.ID)
	if err != nil {
		s.databaseError(w, "get rated session", err)
		return
	}
	writeJSON(w, http.StatusOK, publicSession(refreshed, identity))
}

// RateSession persists satisfaction and flags low scores for QA.
func (s *Store) RateSession(ctx context.Context, tenantID, sessionID string, rating int16, tags []string, actor sessionIdentity) error {
	if rating < 1 || rating > 5 || len(tags) > 10 {
		return errInvalidInput
	}
	for _, tag := range tags {
		if len(tag) > 50 {
			return errInvalidInput
		}
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE `+s.table("support_sessions")+`
		SET rating = $1, rating_tags = $2, needs_qa = ($1::smallint <= 2),
		    ended_at = coalesce(ended_at, now())
		WHERE tenant_id = $3 AND id = $4 AND deleted_at IS NULL`, rating, tags, tenantID, sessionID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrSessionNotFound
	}
	if err := s.auditTx(ctx, tx, tenantID, sessionID, actorForIdentity(actor), actorIDForIdentity(actor), "session_rated", map[string]any{
		"rating": rating, "needs_qa": rating <= 2,
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// CloseSession marks a session ended without deleting retained messages.
func (s *Store) CloseSession(ctx context.Context, tenantID, sessionID, reason string, actor sessionIdentity) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE `+s.table("support_sessions")+`
		SET status = $1, ended_at = coalesce(ended_at, now()), closed_reason = $2
		WHERE tenant_id = $3 AND id = $4 AND deleted_at IS NULL`, int16(SessionStatusClosed), reason, tenantID, sessionID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrSessionNotFound
	}
	if err := s.auditTx(ctx, tx, tenantID, sessionID, actorForIdentity(actor), actorIDForIdentity(actor), "session_closed", map[string]any{"reason": reason}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) getTicketRequestHandler(w http.ResponseWriter, r *http.Request) {
	session, err := s.GetSession(r.Context(), sessionScopeTenant(r), r.PathValue("id"))
	if errors.Is(err, ErrSessionNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "session not found")
		return
	}
	if err != nil {
		s.databaseError(w, "get session", err)
		return
	}
	if _, ok := s.authorizeSession(r, session); !ok {
		writeError(w, http.StatusForbidden, "forbidden", "session access denied")
		return
	}
	request, err := s.TicketRequest(r.Context(), session.TenantID, session.ID)
	if err != nil {
		s.databaseError(w, "build ticket request", err)
		return
	}
	writeJSON(w, http.StatusOK, request)
}

// TicketRequest produces the W61 handoff structure without touching tickets.
func (s *Store) TicketRequest(ctx context.Context, tenantID, sessionID string) (*TicketRequest, error) {
	session, err := s.GetSession(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	description := "用户留言转工单"
	if err := s.pool.QueryRow(ctx, `SELECT content FROM `+s.table("support_messages")+
		` WHERE tenant_id = $1 AND session_id = $2 AND sender_type = $3 ORDER BY id ASC LIMIT 1`,
		tenantID, sessionID, int16(SenderUser)).Scan(&description); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	subject := "在线客服留言（" + session.Channel + "）"
	return &TicketRequest{
		TenantID: tenantID, UserID: session.UserID, SessionID: session.ID,
		Channel: session.Channel, SkillGroup: stringValue(session.SkillGroup),
		Subject: subject, Description: description,
	}, nil
}

func (s *Store) expireSessionHandler(w http.ResponseWriter, r *http.Request) {
	session, err := s.GetSession(r.Context(), sessionScopeTenant(r), r.PathValue("id"))
	if errors.Is(err, ErrSessionNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "session not found")
		return
	}
	if err != nil {
		s.databaseError(w, "get session", err)
		return
	}
	identity, ok := s.authorizeSession(r, session)
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden", "session access denied")
		return
	}
	if session.Status != SessionStatusQueued && session.Status != SessionStatusActive {
		writeError(w, http.StatusConflict, "state_conflict", "session cannot be expired")
		return
	}
	if err := s.exec(r.Context(), `UPDATE `+s.table("support_sessions")+`
		SET status = $1, ended_at = now() WHERE tenant_id = $2 AND id = $3`,
		int16(SessionStatusExpired), identity.tenantID, session.ID); err != nil {
		s.databaseError(w, "expire session", err)
		return
	}
	if err := s.audit(r.Context(), nil, identity.tenantID, session.ID, actorForIdentity(identity), actorIDForIdentity(identity), "session_expired", nil); err != nil {
		s.databaseError(w, "audit expire", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": SessionStatusExpired})
}

func identityForRequest(r *http.Request, bodyTenant string) (sessionIdentity, error) {
	if agent, ok := AgentFromContext(r.Context()); ok {
		return sessionIdentity{tenantID: agent.TenantID, agentID: agent.AgentID}, nil
	}
	if id, ok := api.IdentityFromContext(r.Context()); ok && id.TenantID != "" && id.UserID != "" {
		return sessionIdentity{tenantID: id.TenantID, userID: id.UserID}, nil
	}
	if token := strings.TrimSpace(r.Header.Get("X-Support-Guest-Token")); token != "" {
		parts := strings.SplitN(token, ".", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return sessionIdentity{}, ErrUnauthorized
		}
		return sessionIdentity{tenantID: parts[0], guest: token}, nil
	}
	if strings.TrimSpace(bodyTenant) != "" {
		return sessionIdentity{tenantID: strings.TrimSpace(bodyTenant)}, nil
	}
	return sessionIdentity{}, ErrUnauthorized
}

func sessionScopeTenant(r *http.Request) string {
	if agent, ok := AgentFromContext(r.Context()); ok {
		return agent.TenantID
	}
	if id, ok := api.IdentityFromContext(r.Context()); ok {
		return id.TenantID
	}
	if token := strings.TrimSpace(r.Header.Get("X-Support-Guest-Token")); token != "" {
		parts := strings.SplitN(token, ".", 2)
		if len(parts) == 2 {
			return parts[0]
		}
	}
	return ""
}

func (s *Store) authorizeSession(r *http.Request, session *Session) (sessionIdentity, bool) {
	id, err := identityForRequest(r, "")
	if err != nil || id.tenantID != session.TenantID {
		return id, false
	}
	if id.agentID != "" {
		return id, session.AgentID != nil && *session.AgentID == id.agentID
	}
	if id.userID != "" {
		return id, session.UserID != nil && *session.UserID == id.userID
	}
	if id.guest != "" {
		return id, session.GuestToken != "" && session.GuestToken == id.guest
	}
	return id, false
}

func publicSession(session *Session, actor sessionIdentity) *Session {
	out := *session
	if actor.guest == "" || actor.guest != session.GuestToken {
		out.GuestToken = ""
	}
	return &out
}

func actorForIdentity(id sessionIdentity) int16 {
	switch {
	case id.agentID != "":
		return ActorAgent
	case id.userID != "", id.guest != "":
		return ActorUser
	default:
		return ActorSystem
	}
}

func actorIDForIdentity(id sessionIdentity) string {
	switch {
	case id.agentID != "":
		return id.agentID
	case id.userID != "":
		return id.userID
	default:
		return id.guest
	}
}

func (s *Store) audit(ctx context.Context, tx pgx.Tx, tenantID, sessionID string, actorType int16, actorID, action string, detail map[string]any) error {
	if tx != nil {
		return s.auditTx(ctx, tx, tenantID, sessionID, actorType, actorID, action, detail)
	}
	writeTx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer writeTx.Rollback(ctx)
	if err := s.auditTx(ctx, writeTx, tenantID, sessionID, actorType, actorID, action, detail); err != nil {
		return err
	}
	return writeTx.Commit(ctx)
}

func (s *Store) auditTx(ctx context.Context, tx pgx.Tx, tenantID, sessionID string, actorType int16, actorID, action string, detail map[string]any) error {
	payload := []byte(`{}`)
	if detail != nil {
		encoded, err := json.Marshal(detail)
		if err != nil {
			return err
		}
		payload = encoded
	}
	var sid any
	if sessionID != "" {
		sid = sessionID
	}
	if actorID == "" {
		actorID = "system"
	}
	_, err := tx.Exec(ctx, `INSERT INTO `+s.table("support_session_audit")+`
		(tenant_id, session_id, actor_type, actor_id, action, detail)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb)`, tenantID, sid, actorType, actorID, action, string(payload))
	return err
}

func scanSession(row rowScanner) (*Session, error) {
	var session Session
	var userID, guestToken, skillGroup, agentID *string
	var startedAt, endedAt *time.Time
	var rating *int16
	var tags []string
	var transferRaw []byte
	if err := row.Scan(&session.ID, &session.TenantID, &userID, &guestToken, &session.Channel, &skillGroup,
		&agentID, &session.Status, &session.CreatedAt, &startedAt, &endedAt, &rating, &tags,
		&session.Escalated, &session.NeedsQA, &transferRaw); err != nil {
		return nil, err
	}
	session.UserID, session.GuestToken, session.SkillGroup, session.AgentID = userID, stringValue(guestToken), skillGroup, agentID
	session.StartedAt, session.EndedAt, session.Rating = startedAt, endedAt, rating
	session.RatingTags = tags
	session.TransferContext = map[string]any{}
	if len(transferRaw) > 0 {
		if err := json.Unmarshal(transferRaw, &session.TransferContext); err != nil {
			return nil, err
		}
	}
	return &session, nil
}

func scanChatMessage(row rowScanner) (*ChatMessage, error) {
	var msg ChatMessage
	var senderID, content, fileID *string
	if err := row.Scan(&msg.ID, &msg.SessionID, &msg.SenderType, &senderID, &msg.ContentType, &content, &fileID, &msg.CreatedAt); err != nil {
		return nil, err
	}
	msg.SenderID, msg.Content, msg.FileID = senderID, stringValue(content), stringValue(fileID)
	return &msg, nil
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
