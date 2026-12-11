package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"bcgame/internal/api"
)

func setupInbox(t *testing.T) (*Inbox, *pgxpool.Pool, *http.ServeMux) {
	t.Helper()
	ctx := context.Background()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
	}
	const schema = "w0_inbox"
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		pool.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
		pool.Close()
	})
	body, err := os.ReadFile("../../db/notify/migrations/001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(body)); err != nil {
		t.Fatal(err)
	}
	inbox, err := NewInbox(pool, schema)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	inbox.RegisterRoutes(mux)
	return inbox, pool, mux
}

func seedMessage(t *testing.T, pool *pgxpool.Pool, id, tenant, user string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `INSERT INTO inapp_messages
		(id,tenant_id,user_id,event_id,event_key,topic,template_code,subject,body,locale)
		VALUES ($1,$2,$3,$4,$5,'bet_cancelled','bob.cancel.notice','撤单通知','您的注单已撤销','zh-CN')`,
		id, tenant, user, "ev-"+id, "key-"+id); err != nil {
		t.Fatal(err)
	}
}

// seedMessageAt seeds a message with an explicit created_at so ordering and
// cursor tests stay deterministic.
func seedMessageAt(t *testing.T, pool *pgxpool.Pool, id, tenant, user string, createdAt time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `INSERT INTO inapp_messages
		(id,tenant_id,user_id,event_id,event_key,topic,template_code,subject,body,locale,created_at)
		VALUES ($1,$2,$3,$4,$5,'bet_cancelled','bob.cancel.notice','撤单通知','您的注单已撤销','zh-CN',$6)`,
		id, tenant, user, "ev-"+id, "key-"+id, createdAt.UTC()); err != nil {
		t.Fatal(err)
	}
}

func inboxRequest(mux *http.ServeMux, method, path, tenant, user string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req = req.WithContext(api.WithIdentity(req.Context(), api.Identity{TenantID: tenant, UserID: user}))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func anonymousRequest(mux *http.ServeMux, method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

type inboxPage struct {
	Data []InboxMessage `json:"data"`
	Meta struct {
		NextCursor string `json:"next_cursor"`
		HasMore    bool   `json:"has_more"`
	} `json:"meta"`
}

func decodeEnvelope(t *testing.T, rec *httptest.ResponseRecorder) inboxPage {
	t.Helper()
	var body inboxPage
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode envelope: %v body=%s", err, rec.Body.String())
	}
	return body
}

func TestInboxListsOnlyOwnMessages(t *testing.T) {
	_, pool, mux := setupInbox(t)
	seedMessage(t, pool, "m1", "t1", "u1")
	seedMessage(t, pool, "m2", "t1", "u2")
	seedMessage(t, pool, "m3", "t2", "u1")
	rec := inboxRequest(mux, http.MethodGet, "/v1/messages", "t1", "u1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Data []InboxMessage `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Data) != 1 || body.Data[0].ID != "m1" {
		t.Fatalf("messages=%+v want only m1", body.Data)
	}
	msg := body.Data[0]
	if msg.Topic != "bet_cancelled" || msg.TemplateCode != "bob.cancel.notice" {
		t.Fatalf("payload=%+v", msg)
	}
	if msg.Subject != "撤单通知" || msg.Body != "您的注单已撤销" || msg.Locale != "zh-CN" {
		t.Fatalf("payload=%+v", msg)
	}
	if msg.ReadAt != nil {
		t.Fatalf("read_at=%v want nil for unread", msg.ReadAt)
	}
	if msg.CreatedAt.IsZero() {
		t.Fatal("created_at must be returned")
	}
}

func TestInboxUnreadCountAndReadAll(t *testing.T) {
	_, pool, mux := setupInbox(t)
	seedMessage(t, pool, "m1", "t1", "u1")
	seedMessage(t, pool, "m2", "t1", "u1")
	rec := inboxRequest(mux, http.MethodGet, "/v1/messages/unread-count", "t1", "u1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	var count struct {
		Data struct {
			Unread int `json:"unread"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &count); err != nil {
		t.Fatal(err)
	}
	if count.Data.Unread != 2 {
		t.Fatalf("unread=%d want 2", count.Data.Unread)
	}
	if rec := inboxRequest(mux, http.MethodPost, "/v1/messages/read-all", "t1", "u1"); rec.Code != http.StatusNoContent {
		t.Fatalf("read-all status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = inboxRequest(mux, http.MethodGet, "/v1/messages/unread-count", "t1", "u1")
	_ = json.Unmarshal(rec.Body.Bytes(), &count)
	if count.Data.Unread != 0 {
		t.Fatalf("unread after read-all=%d want 0", count.Data.Unread)
	}
}

func TestInboxCannotReadOthersMessage(t *testing.T) {
	_, pool, mux := setupInbox(t)
	seedMessage(t, pool, "m1", "t1", "u1")
	rec := inboxRequest(mux, http.MethodPost, "/v1/messages/m1/read", "t1", "u2")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("cross-user read status=%d want 404", rec.Code)
	}
	rec = inboxRequest(mux, http.MethodDelete, "/v1/messages/m1", "t2", "u1")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant delete status=%d want 404", rec.Code)
	}
	// The owner's row must be untouched by another tenant/user request.
	var readAt, deletedAt *time.Time
	if err := pool.QueryRow(context.Background(),
		`SELECT read_at, deleted_at FROM inapp_messages WHERE id='m1'`).Scan(&readAt, &deletedAt); err != nil {
		t.Fatal(err)
	}
	if readAt != nil || deletedAt != nil {
		t.Fatalf("cross-scope request mutated row: read_at=%v deleted_at=%v", readAt, deletedAt)
	}
}

func TestInboxSoftDeleteHidesMessage(t *testing.T) {
	_, pool, mux := setupInbox(t)
	seedMessage(t, pool, "m1", "t1", "u1")
	rec := inboxRequest(mux, http.MethodDelete, "/v1/messages/m1", "t1", "u1")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete status=%d", rec.Code)
	}
	rec = inboxRequest(mux, http.MethodGet, "/v1/messages", "t1", "u1")
	body := decodeEnvelope(t, rec)
	if len(body.Data) != 0 {
		t.Fatalf("deleted message still listed: %+v", body.Data)
	}
	var deleted bool
	if err := pool.QueryRow(context.Background(), `SELECT deleted_at IS NOT NULL FROM inapp_messages WHERE id='m1'`).Scan(&deleted); err != nil {
		t.Fatal(err)
	}
	if !deleted {
		t.Fatal("delete must be soft")
	}
	// A deleted message leaves the unread counter and cannot be re-read.
	var count struct {
		Data struct {
			Unread int `json:"unread"`
		} `json:"data"`
	}
	rec = inboxRequest(mux, http.MethodGet, "/v1/messages/unread-count", "t1", "u1")
	_ = json.Unmarshal(rec.Body.Bytes(), &count)
	if count.Data.Unread != 0 {
		t.Fatalf("unread after delete=%d want 0", count.Data.Unread)
	}
	if rec := inboxRequest(mux, http.MethodPost, "/v1/messages/m1/read", "t1", "u1"); rec.Code != http.StatusNotFound {
		t.Fatalf("read deleted status=%d want 404", rec.Code)
	}
	if rec := inboxRequest(mux, http.MethodDelete, "/v1/messages/m1", "t1", "u1"); rec.Code != http.StatusNotFound {
		t.Fatalf("double delete status=%d want 404", rec.Code)
	}
}

func TestInboxMarkReadSetsReadAtOnce(t *testing.T) {
	_, pool, mux := setupInbox(t)
	seedMessage(t, pool, "m1", "t1", "u1")
	if rec := inboxRequest(mux, http.MethodPost, "/v1/messages/m1/read", "t1", "u1"); rec.Code != http.StatusNoContent {
		t.Fatalf("first read status=%d body=%s", rec.Code, rec.Body.String())
	}
	var readAt *time.Time
	if err := pool.QueryRow(context.Background(), `SELECT read_at FROM inapp_messages WHERE id='m1'`).Scan(&readAt); err != nil {
		t.Fatal(err)
	}
	if readAt == nil {
		t.Fatal("read_at must be set")
	}
	first := *readAt
	// Replaying the read must stay 204 and never overwrite the first read time.
	if rec := inboxRequest(mux, http.MethodPost, "/v1/messages/m1/read", "t1", "u1"); rec.Code != http.StatusNoContent {
		t.Fatalf("replay read status=%d", rec.Code)
	}
	if err := pool.QueryRow(context.Background(), `SELECT read_at FROM inapp_messages WHERE id='m1'`).Scan(&readAt); err != nil {
		t.Fatal(err)
	}
	if readAt == nil || !readAt.Equal(first) {
		t.Fatalf("read_at changed on replay: %v want %v", readAt, first)
	}
	if rec := inboxRequest(mux, http.MethodPost, "/v1/messages/missing/read", "t1", "u1"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown message status=%d want 404", rec.Code)
	}
}

func TestInboxCursorPagination(t *testing.T) {
	_, pool, mux := setupInbox(t)
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	for k, id := range []string{"m1", "m2", "m3"} {
		seedMessageAt(t, pool, id, "t1", "u1", base.Add(time.Duration(k)*time.Minute))
	}
	rec := inboxRequest(mux, http.MethodGet, "/v1/messages?limit=2", "t1", "u1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	page := decodeEnvelope(t, rec)
	if len(page.Data) != 2 || page.Data[0].ID != "m3" || page.Data[1].ID != "m2" {
		t.Fatalf("newest-first page=%+v want m3,m2", page.Data)
	}
	if !page.Meta.HasMore || page.Meta.NextCursor == "" {
		t.Fatalf("meta=%+v want has_more with cursor", page.Meta)
	}
	rec = inboxRequest(mux, http.MethodGet,
		"/v1/messages?limit=2&cursor="+url.QueryEscape(page.Meta.NextCursor), "t1", "u1")
	page = decodeEnvelope(t, rec)
	if len(page.Data) != 1 || page.Data[0].ID != "m1" {
		t.Fatalf("second page=%+v want m1", page.Data)
	}
	if page.Meta.HasMore {
		t.Fatalf("last page has_more=%v", page.Meta.HasMore)
	}
}

func TestInboxLimitBoundary(t *testing.T) {
	_, pool, mux := setupInbox(t)
	seedMessage(t, pool, "m1", "t1", "u1")
	// The maximum accepted limit must succeed.
	if rec := inboxRequest(mux, http.MethodGet, "/v1/messages?limit=500", "t1", "u1"); rec.Code != http.StatusOK {
		t.Fatalf("limit=500 status=%d want 200 body=%s", rec.Code, rec.Body.String())
	}
	// One past the maximum must be rejected.
	rec := inboxRequest(mux, http.MethodGet, "/v1/messages?limit=501", "t1", "u1")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("limit=501 status=%d want 422 body=%s", rec.Code, rec.Body.String())
	}
	var errBody struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil {
		t.Fatal(err)
	}
	if errBody.Code != "MSG_INVALID_LIMIT" {
		t.Fatalf("limit=501 code=%s want MSG_INVALID_LIMIT", errBody.Code)
	}
	if !contains(errBody.Message, "1..500") || contains(errBody.Message, "1..100") {
		t.Fatalf("limit=501 message=%q want 1..500", errBody.Message)
	}
}

func TestInboxUnreadFilterAndValidation(t *testing.T) {
	_, pool, mux := setupInbox(t)
	seedMessage(t, pool, "m1", "t1", "u1")
	seedMessage(t, pool, "m2", "t1", "u1")
	if rec := inboxRequest(mux, http.MethodPost, "/v1/messages/m1/read", "t1", "u1"); rec.Code != http.StatusNoContent {
		t.Fatalf("read status=%d", rec.Code)
	}
	rec := inboxRequest(mux, http.MethodGet, "/v1/messages?unread=true", "t1", "u1")
	body := decodeEnvelope(t, rec)
	if len(body.Data) != 1 || body.Data[0].ID != "m2" {
		t.Fatalf("unread filter=%+v want only m2", body.Data)
	}
	// Empty result set must still be a JSON array.
	if rec := inboxRequest(mux, http.MethodGet, "/v1/messages?unread=true", "t1", "u9"); rec.Code != http.StatusOK {
		t.Fatalf("empty list status=%d", rec.Code)
	} else if got := rec.Body.String(); !json.Valid([]byte(got)) || !contains(got, `"data":[]`) {
		t.Fatalf("empty list must be data:[] body=%s", got)
	}
	cases := []struct {
		path string
		code string
	}{
		{"/v1/messages?limit=0", "MSG_INVALID_LIMIT"},
		{"/v1/messages?limit=501", "MSG_INVALID_LIMIT"},
		{"/v1/messages?limit=abc", "MSG_INVALID_LIMIT"},
		{"/v1/messages?cursor=not-a-cursor", "MSG_INVALID_CURSOR"},
		{"/v1/messages?cursor=2026-01-01T00%3A00%3A00Z_", "MSG_INVALID_CURSOR"},
	}
	for _, c := range cases {
		rec := inboxRequest(mux, http.MethodGet, c.path, "t1", "u1")
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s status=%d want 422 body=%s", c.path, rec.Code, rec.Body.String())
		}
		var errBody struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil {
			t.Fatal(err)
		}
		if errBody.Code != c.code {
			t.Fatalf("%s code=%s want %s", c.path, errBody.Code, c.code)
		}
	}
}

func TestInboxRequiresIdentity(t *testing.T) {
	_, _, mux := setupInbox(t)
	paths := []struct{ method, path string }{
		{http.MethodGet, "/v1/messages"},
		{http.MethodGet, "/v1/messages/unread-count"},
		{http.MethodPost, "/v1/messages/m1/read"},
		{http.MethodPost, "/v1/messages/read-all"},
		{http.MethodDelete, "/v1/messages/m1"},
	}
	for _, p := range paths {
		rec := anonymousRequest(mux, p.method, p.path)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s status=%d want 401 body=%s", p.method, p.path, rec.Code, rec.Body.String())
		}
		var errBody struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil {
			t.Fatal(err)
		}
		if errBody.Code != "AUTH_REQUIRED" {
			t.Fatalf("%s %s code=%s want AUTH_REQUIRED", p.method, p.path, errBody.Code)
		}
	}
}

func TestNewInboxValidatesSchema(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	for _, schema := range []string{"", "1abc", "a b", "schema; DROP TABLE x", string(make([]byte, 64))} {
		if _, err := NewInbox(pool, schema); err == nil {
			t.Fatalf("schema %q must be rejected", schema)
		}
	}
	if _, err := NewInbox(nil, "w0_inbox"); err == nil {
		t.Fatal("nil pool must be rejected")
	}
	inbox, err := NewInbox(pool, "w0_inbox")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	inbox.RegisterRoutes(mux)
	if rec := inboxRequest(mux, http.MethodGet, "/v1/messages", "t1", "u1"); rec.Code == http.StatusNotImplemented {
		t.Fatal("routes must be registered")
	}
}

func contains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
