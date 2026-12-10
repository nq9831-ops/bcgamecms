package support

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"bcgame/internal/api"
)

var csSessionSchemaSeq atomic.Uint32

type testCSSessionEnv struct {
	store *Store
	pool  *pgxpool.Pool
	mux   *http.ServeMux
}

type csSession struct {
	ID               string         `json:"id"`
	TenantID         string         `json:"tenant_id"`
	UserID           *string        `json:"user_id"`
	GuestToken       string         `json:"guest_token"`
	Channel          string         `json:"channel"`
	SkillGroup       *string        `json:"skill_group"`
	AgentID          *string        `json:"agent_id"`
	Status           int16          `json:"status"`
	QueueEstimateSec int            `json:"queue_estimate_sec"`
	Escalated        bool           `json:"escalated"`
	NeedsQA          bool           `json:"needs_qa"`
	Rating           *int16         `json:"rating"`
	RatingTags       []string       `json:"rating_tags"`
	TransferContext  map[string]any `json:"transfer_context"`
	CreatedAt        time.Time      `json:"created_at"`
}

type csMessage struct {
	ID          int64     `json:"id"`
	SessionID   string    `json:"session_id"`
	SenderType  int16     `json:"sender_type"`
	SenderID    *string   `json:"sender_id"`
	ContentType string    `json:"content_type"`
	Content     string    `json:"content"`
	FileID      string    `json:"file_id"`
	PreviewURL  string    `json:"preview_url"`
	CreatedAt   time.Time `json:"created_at"`
}

type csSessionList struct {
	Items []csSession `json:"items"`
}

func setupCSSession(t *testing.T) *testCSSessionEnv {
	t.Helper()
	ctx := context.Background()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	schema := fmt.Sprintf("w60_cs_%d", csSessionSchemaSeq.Add(1))
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatalf("ping postgres: %v", err)
	}
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		pool.Close()
		t.Fatalf("prepare schema: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE"); err != nil {
			t.Errorf("drop schema: %v", err)
		}
		pool.Close()
	})
	for _, path := range []string{
		"../../db/support/migrations/001_tickets.sql",
		"../../db/support/migrations/002_cs_schema.sql",
		"../../db/support/migrations/003_cs_session.sql",
	} {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", path, err)
		}
	}
	store, err := NewStore(pool, schema)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	mux := http.NewServeMux()
	store.RegisterSupportRoutes(mux)
	return &testCSSessionEnv{store: store, pool: pool, mux: mux}
}

func csRequest(t *testing.T, env *testCSSessionEnv, ctx context.Context, method, path string, body any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request: %v", err)
		}
	}
	req := httptest.NewRequestWithContext(ctx, method, path, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, req)
	return rec
}

func csDecode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %d %q: %v", rec.Code, rec.Body.String(), err)
	}
	return out
}

func createCSSession(t *testing.T, env *testCSSessionEnv, ctx context.Context, body map[string]any, headers map[string]string) csSession {
	t.Helper()
	rec := csRequest(t, env, ctx, http.MethodPost, "/v1/support/sessions", body, headers)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create session: got %d %s", rec.Code, rec.Body.String())
	}
	return csDecode[csSession](t, rec)
}

func sendCSMessage(t *testing.T, env *testCSSessionEnv, ctx context.Context, sessionID string, body map[string]any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return csRequest(t, env, ctx, http.MethodPost, "/v1/support/sessions/"+sessionID+"/messages", body, headers)
}

func getCSSession(t *testing.T, env *testCSSessionEnv, ctx context.Context, sessionID string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return csRequest(t, env, ctx, http.MethodGet, "/v1/support/sessions/"+sessionID, nil, headers)
}

type fakeFileStore struct {
	data  map[string][]byte
	saves int
}

func newFakeFileStore() *fakeFileStore {
	return &fakeFileStore{data: map[string][]byte{}}
}

func (f *fakeFileStore) Save(_ context.Context, tenantID, namespace, _ string, data []byte, _ string) (string, error) {
	sum := sha256.Sum256(data)
	key := tenantID + "/" + namespace + "/" + hex.EncodeToString(sum[:])
	f.data[key] = append([]byte(nil), data...)
	f.saves++
	return key, nil
}

func (f *fakeFileStore) Open(_ context.Context, key string) (io.ReadCloser, error) {
	data, ok := f.data[key]
	if !ok {
		return nil, fmt.Errorf("missing key %q", key)
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (f *fakeFileStore) Stat(ctx context.Context, key string) (int64, error) {
	reader, err := f.Open(ctx, key)
	if err != nil {
		return 0, err
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	return int64(len(data)), err
}

func (f *fakeFileStore) Delete(_ context.Context, key string) error {
	delete(f.data, key)
	return nil
}

func (f *fakeFileStore) List(context.Context) ([]FileInfo, error) {
	return nil, nil
}

func TestSessionCreateUsesContextIdentityAndIgnoresImpersonation(t *testing.T) {
	env := setupCSSession(t)
	upsertAgent(t, env, "t1", "a1", AgentStatusOnline, []string{"deposit"}, 5)
	ctx := api.WithIdentity(context.Background(), api.Identity{TenantID: "t1", UserID: "real-user"})
	session := createCSSession(t, env, ctx, map[string]any{
		"tenant_id": "evil", "user_id": "attacker", "channel": "h5", "skill_group": "deposit",
	}, map[string]string{"X-Support-Guest-Token": "bogus"})
	if session.TenantID != "t1" || session.UserID == nil || *session.UserID != "real-user" {
		t.Fatalf("identity must come from context: %+v", session)
	}
	if session.Status != SessionStatusActive || session.AgentID == nil || *session.AgentID != "a1" {
		t.Fatalf("expected auto assignment: %+v", session)
	}
	if rec := getCSSession(t, env, ctx, session.ID, nil); rec.Code != http.StatusOK {
		t.Fatalf("owner read: %d %s", rec.Code, rec.Body.String())
	}
	other := api.WithIdentity(context.Background(), api.Identity{TenantID: "t1", UserID: "someone-else"})
	if rec := getCSSession(t, env, other, session.ID, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-user read: %d %s", rec.Code, rec.Body.String())
	}
	if rec := csRequest(t, env, other, http.MethodGet, "/v1/support/sessions?user_id=real-user", nil, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("query user_id must be rejected: %d %s", rec.Code, rec.Body.String())
	}
}

func TestGuestSessionIsLimitedAndSoftDeletable(t *testing.T) {
	env := setupCSSession(t)
	guest := createCSSession(t, env, context.Background(), map[string]any{
		"tenant_id": "t1", "channel": "h5", "skill_group": "deposit",
	}, nil)
	if guest.UserID != nil || guest.GuestToken == "" {
		t.Fatalf("guest identity mismatch: %+v", guest)
	}
	headers := map[string]string{"X-Support-Guest-Token": guest.GuestToken}
	if rec := sendCSMessage(t, env, context.Background(), guest.ID, map[string]any{
		"content_type": "text/plain", "content": "你好",
	}, headers); rec.Code != http.StatusCreated {
		t.Fatalf("guest text: %d %s", rec.Code, rec.Body.String())
	}
	if rec := sendCSMessage(t, env, context.Background(), guest.ID, map[string]any{
		"content_type": "image/png", "attachment": map[string]any{"mime": "image/png", "data_base64": "aGVsbG8=", "filename": "x.png"},
	}, headers); rec.Code != http.StatusForbidden {
		t.Fatalf("guest attachment must be forbidden: %d %s", rec.Code, rec.Body.String())
	}
	if rec := csRequest(t, env, context.Background(), http.MethodDelete, "/v1/support/sessions/"+guest.ID, nil, headers); rec.Code != http.StatusOK {
		t.Fatalf("guest delete: %d %s", rec.Code, rec.Body.String())
	}
	if rec := getCSSession(t, env, context.Background(), guest.ID, headers); rec.Code != http.StatusNotFound {
		t.Fatalf("deleted session must be hidden: %d %s", rec.Code, rec.Body.String())
	}
}

func TestAttachmentGoesThroughFileStoreOnly(t *testing.T) {
	env := setupCSSession(t)
	fs := newFakeFileStore()
	env.store.SetFileStore(fs)
	ctx := api.WithIdentity(context.Background(), api.Identity{TenantID: "t1", UserID: "u1"})
	session := createCSSession(t, env, ctx, map[string]any{"channel": "app"}, nil)
	png := []byte("\x89PNG\r\n\x1a\npreview")
	rec := sendCSMessage(t, env, ctx, session.ID, map[string]any{
		"content_type": "image/png",
		"attachment": map[string]any{
			"mime": "image/png", "filename": "proof.png", "data_base64": base64.StdEncoding.EncodeToString(png),
		},
	}, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("attach image: %d %s", rec.Code, rec.Body.String())
	}
	msg := csDecode[csMessage](t, rec)
	if msg.FileID == "" || fs.saves != 1 {
		t.Fatalf("filestore not used: %+v saves=%d", msg, fs.saves)
	}
	view := csRequest(t, env, ctx, http.MethodGet, "/v1/support/sessions/"+session.ID+"/attachments/"+msg.FileID, nil, nil)
	if view.Code != http.StatusOK || !bytes.Equal(view.Body.Bytes(), png) {
		t.Fatalf("preview: %d %q", view.Code, view.Body.String())
	}
	if view.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("preview mime = %q", view.Header().Get("Content-Type"))
	}
	if rec := sendCSMessage(t, env, ctx, session.ID, map[string]any{
		"content_type": "image/png",
		"attachment":   map[string]any{"mime": "application/x-sh", "data_base64": base64.StdEncoding.EncodeToString(png)},
	}, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("mime whitelist: %d %s", rec.Code, rec.Body.String())
	}
}

func TestSessionRatingHistoryAndRetention(t *testing.T) {
	env := setupCSSession(t)
	ctx := api.WithIdentity(context.Background(), api.Identity{TenantID: "t1", UserID: "u1"})
	session := createCSSession(t, env, ctx, map[string]any{"channel": "h5"}, nil)
	rec := csRequest(t, env, ctx, http.MethodPost, "/v1/support/sessions/"+session.ID+"/rating", map[string]any{
		"rating": 2, "tags": []string{"慢", "重复提问"},
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("rating: %d %s", rec.Code, rec.Body.String())
	}
	detail := csDecode[csSession](t, getCSSession(t, env, ctx, session.ID, nil))
	if detail.Rating == nil || *detail.Rating != 2 || !detail.NeedsQA || len(detail.RatingTags) != 2 {
		t.Fatalf("low rating must route to QA: %+v", detail)
	}
	list := csDecode[csSessionList](t, csRequest(t, env, ctx, http.MethodGet, "/v1/support/sessions", nil, nil))
	if len(list.Items) != 1 || list.Items[0].ID != session.ID {
		t.Fatalf("history: %+v", list)
	}
	if _, err := env.pool.Exec(context.Background(), `UPDATE support_sessions SET queued_at = $1 WHERE id = $2`, time.Now().Add(-4*365*24*time.Hour), session.ID); err != nil {
		t.Fatalf("backdate session: %v", err)
	}
	list = csDecode[csSessionList](t, csRequest(t, env, ctx, http.MethodGet, "/v1/support/sessions", nil, nil))
	if len(list.Items) != 0 {
		t.Fatalf("retention must exclude older sessions: %+v", list)
	}
}

func TestTicketRequestIsProducedWithoutAgent(t *testing.T) {
	env := setupCSSession(t)
	ctx := api.WithIdentity(context.Background(), api.Identity{TenantID: "t1", UserID: "u1"})
	session := createCSSession(t, env, ctx, map[string]any{
		"channel": "im", "skill_group": "withdrawal", "message": "提现未到账",
	}, nil)
	if session.Status != SessionStatusQueued || session.QueueEstimateSec != 600 {
		t.Fatalf("queued session: %+v", session)
	}
	rec := csRequest(t, env, ctx, http.MethodGet, "/v1/support/sessions/"+session.ID+"/ticket-request", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("ticket request: %d %s", rec.Code, rec.Body.String())
	}
	var request TicketRequest
	if err := json.Unmarshal(rec.Body.Bytes(), &request); err != nil {
		t.Fatal(err)
	}
	if request.SessionID != session.ID || request.TenantID != "t1" || request.SkillGroup != "withdrawal" || request.Description != "提现未到账" {
		t.Fatalf("bad ticket request: %+v", request)
	}
	if rec := csRequest(t, env, ctx, http.MethodPost, "/v1/support/sessions/"+session.ID+"/expire", map[string]any{}, nil); rec.Code != http.StatusOK {
		t.Fatalf("expire: %d %s", rec.Code, rec.Body.String())
	}
}
