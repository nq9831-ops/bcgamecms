package support

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"
)

const testDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"

type testTicket struct {
	NextMessageCursor string        `json:"next_message_cursor"`
	ID                string        `json:"id"`
	TicketNo          string        `json:"ticket_no"`
	TenantID          string        `json:"tenant_id"`
	UserID            string        `json:"user_id"`
	Type              string        `json:"type"`
	Status            int           `json:"status"`
	Priority          int           `json:"priority"`
	Subject           string        `json:"subject"`
	Description       string        `json:"description"`
	ResolvedAt        *time.Time    `json:"resolved_at"`
	ClosedAt          *time.Time    `json:"closed_at"`
	CreatedAt         time.Time     `json:"created_at"`
	UpdatedAt         time.Time     `json:"updated_at"`
	Messages          []testMessage `json:"messages"`
}

type testMessage struct {
	ID         int64     `json:"id"`
	TicketID   string    `json:"ticket_id"`
	SenderType int       `json:"sender_type"`
	SenderID   *string   `json:"sender_id"`
	Body       string    `json:"body"`
	IsInternal bool      `json:"is_internal"`
	CreatedAt  time.Time `json:"created_at"`
}

type testList struct {
	Items      []testTicket `json:"items"`
	NextCursor string       `json:"next_cursor"`
}

type testEnv struct {
	store *Store
	pool  *pgxpool.Pool
	mux   *http.ServeMux
}

func setupSupport(t *testing.T) *testEnv {
	t.Helper()
	ctx := context.Background()
	config, err := pgxpool.ParseConfig(testDSN)
	if err != nil {
		t.Fatalf("parse database config: %v", err)
	}
	config.ConnConfig.RuntimeParams["search_path"] = "adm_support"
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatalf("ping postgres: %v", err)
	}
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS adm_support CASCADE; CREATE SCHEMA adm_support;"); err != nil {
		pool.Close()
		t.Fatalf("reset adm_support schema: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS adm_support CASCADE;"); err != nil {
			t.Errorf("cleanup schema: %v", err)
		}
		pool.Close()
	})
	migration, err := os.ReadFile("../../db/support/migrations/001_tickets.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	if _, err := pool.Exec(ctx, string(migration)); err != nil {
		t.Fatalf("apply migration: %v", err)
	}
	store, err := NewStore(pool, "adm_support")
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	mux := http.NewServeMux()
	store.RegisterRoutes(mux)
	return &testEnv{store: store, pool: pool, mux: mux}
}

func request(t *testing.T, env *testEnv, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var data []byte
	var err error
	if body != nil {
		data, err = json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, req)
	return rec
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(rec.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode response %d %q: %v", rec.Code, rec.Body.String(), err)
	}
	return value
}

func createTicket(t *testing.T, env *testEnv, body map[string]any) testTicket {
	t.Helper()
	rec := request(t, env, http.MethodPost, "/v1/admin/tickets", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create ticket: got %d %s", rec.Code, rec.Body.String())
	}
	return decode[testTicket](t, rec)
}

func validCreate(tenant string) map[string]any {
	return map[string]any{
		"tenant_id": tenant, "user_id": "user-1", "type": "deposit", "priority": 2,
		"subject": "Deposit missing", "description": "Please investigate",
	}
}

func TestNewStoreValidatesSchema(t *testing.T) {
	env := setupSupport(t)
	for _, schema := range []string{"", "adm-support", "adm_support; DROP SCHEMA public", "1adm", "adm.support", " adm_support"} {
		if _, err := NewStore(env.pool, schema); err == nil {
			t.Errorf("NewStore(%q) must reject invalid identifier", schema)
		}
	}
	if _, err := NewStore(env.pool, "adm_support"); err != nil {
		t.Fatalf("NewStore valid schema: %v", err)
	}
	if _, err := NewStore(nil, "adm_support"); err == nil {
		t.Fatal("NewStore nil pool must fail")
	}
}

func TestCreateTicketDefaultsAndValidation(t *testing.T) {
	env := setupSupport(t)
	body := validCreate("tenant-a")
	delete(body, "priority")
	ticket := createTicket(t, env, body)
	if ticket.Status != 1 || ticket.Priority != 2 {
		t.Fatalf("defaults: status=%d priority=%d", ticket.Status, ticket.Priority)
	}
	if !strings.HasPrefix(ticket.TicketNo, "T") || len(ticket.TicketNo) != 27 {
		t.Fatalf("ticket_no = %q, want T + ULID", ticket.TicketNo)
	}
	if _, err := ulid.Parse(ticket.TicketNo[1:]); err != nil {
		t.Fatalf("ticket_no ULID: %v", err)
	}
	if ticket.ID == "" || ticket.CreatedAt.IsZero() || ticket.UpdatedAt.IsZero() {
		t.Fatalf("missing id/timestamps: %+v", ticket)
	}
	for _, typ := range []string{"deposit", "withdrawal", "bet", "account", "kyc", "promo", "complaint", "other"} {
		body = validCreate("tenant-a")
		body["type"] = typ
		createTicket(t, env, body)
	}
	for _, field := range []string{"tenant_id", "user_id", "type", "subject", "description"} {
		body = validCreate("tenant-a")
		delete(body, field)
		if rec := request(t, env, http.MethodPost, "/v1/admin/tickets", body); rec.Code != http.StatusBadRequest {
			t.Errorf("missing %s: got %d %s", field, rec.Code, rec.Body.String())
		}
	}
	for _, tc := range []struct {
		field string
		value any
	}{{"type", "unknown"}, {"type", ""}, {"priority", -1}, {"priority", 4}, {"priority", 1.5}} {
		body = validCreate("tenant-a")
		body[tc.field] = tc.value
		if rec := request(t, env, http.MethodPost, "/v1/admin/tickets", body); rec.Code != http.StatusBadRequest {
			t.Errorf("invalid %s=%v: got %d %s", tc.field, tc.value, rec.Code, rec.Body.String())
		}
	}
	for _, raw := range []string{`{`, `null`, `[]`, `{"priority":2} trailing`} {
		req := httptest.NewRequest(http.MethodPost, "/v1/admin/tickets", strings.NewReader(raw))
		rec := httptest.NewRecorder()
		env.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("malformed JSON %q: got %d %s", raw, rec.Code, rec.Body.String())
		}
	}
}

func TestListPaginationAndFiltering(t *testing.T) {
	env := setupSupport(t)
	first := createTicket(t, env, validCreate("tenant-a"))
	second := createTicket(t, env, validCreate("tenant-a"))
	third := createTicket(t, env, validCreate("tenant-a"))
	createTicket(t, env, validCreate("tenant-b"))
	if _, err := env.pool.Exec(context.Background(), `UPDATE adm_support.tickets SET created_at = '2026-01-01T00:00:00Z' WHERE id = ANY($1)`, []string{first.ID, second.ID, third.ID}); err != nil {
		t.Fatalf("tie created_at: %v", err)
	}
	if rec := request(t, env, http.MethodPatch, "/v1/admin/tickets/"+second.ID, map[string]any{"status": 2}); rec.Code != http.StatusOK {
		t.Fatalf("update second: %d %s", rec.Code, rec.Body.String())
	}
	page := decode[testList](t, request(t, env, http.MethodGet, "/v1/admin/tickets?tenant_id=tenant-a&limit=2", nil))
	if len(page.Items) != 2 || page.Items[0].ID != third.ID || page.Items[1].ID != second.ID || page.NextCursor == "" {
		t.Fatalf("first page: %+v", page)
	}
	page2 := decode[testList](t, request(t, env, http.MethodGet, "/v1/admin/tickets?tenant_id=tenant-a&limit=2&cursor="+page.NextCursor, nil))
	if len(page2.Items) != 1 || page2.Items[0].ID != first.ID || page2.NextCursor != "" {
		t.Fatalf("second page: %+v", page2)
	}
	filtered := decode[testList](t, request(t, env, http.MethodGet, "/v1/admin/tickets?tenant_id=tenant-a&status=2&limit=200", nil))
	if len(filtered.Items) != 1 || filtered.Items[0].ID != second.ID {
		t.Fatalf("status filter: %+v", filtered)
	}
	defaultPage := decode[testList](t, request(t, env, http.MethodGet, "/v1/admin/tickets?tenant_id=tenant-a", nil))
	if len(defaultPage.Items) != 3 {
		t.Fatalf("default list: %+v", defaultPage)
	}
	for _, query := range []string{"", "?tenant_id=", "?tenant_id=tenant-a&limit=0", "?tenant_id=tenant-a&limit=-1", "?tenant_id=tenant-a&limit=201", "?tenant_id=tenant-a&limit=abc", "?tenant_id=tenant-a&status=0", "?tenant_id=tenant-a&status=5", "?tenant_id=tenant-a&status=abc", "?tenant_id=tenant-a&cursor=%25%25%25", "?tenant_id=tenant-a&cursor=" + base64.RawURLEncoding.EncodeToString([]byte(`not-json`))} {
		if rec := request(t, env, http.MethodGet, "/v1/admin/tickets"+query, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("invalid list %q: got %d %s", query, rec.Code, rec.Body.String())
		}
	}
}

func TestDetailAndMessages(t *testing.T) {
	env := setupSupport(t)
	ticket := createTicket(t, env, validCreate("tenant-a"))
	path := "/v1/admin/tickets/" + ticket.ID
	oldUpdated := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := env.pool.Exec(context.Background(), `UPDATE adm_support.tickets SET updated_at = $1 WHERE id = $2`, oldUpdated, ticket.ID); err != nil {
		t.Fatalf("set old updated_at: %v", err)
	}
	for _, body := range []map[string]any{
		{"body": "public reply", "is_internal": false},
		{"sender_type": 4, "sender_id": "system", "body": "internal note", "is_internal": true},
	} {
		if rec := request(t, env, http.MethodPost, path+"/messages", body); rec.Code != http.StatusCreated {
			t.Fatalf("append message: %d %s", rec.Code, rec.Body.String())
		}
	}
	detail := decode[testTicket](t, request(t, env, http.MethodGet, path, nil))
	if !detail.UpdatedAt.After(oldUpdated) {
		t.Fatalf("message did not update ticket updated_at: %s", detail.UpdatedAt)
	}
	if len(detail.Messages) != 2 {
		t.Fatalf("messages: %+v", detail.Messages)
	}
	if detail.Messages[0].SenderType != 2 || detail.Messages[0].Body != "public reply" || detail.Messages[0].IsInternal {
		t.Fatalf("default sender: %+v", detail.Messages[0])
	}
	if detail.Messages[1].SenderType != 4 || !detail.Messages[1].IsInternal || detail.Messages[1].SenderID == nil || *detail.Messages[1].SenderID != "system" {
		t.Fatalf("internal message: %+v", detail.Messages[1])
	}
	for _, tc := range []struct {
		body any
		code int
	}{
		{map[string]any{}, 400},
		{map[string]any{"body": "   "}, 400},
		{map[string]any{"body": "x", "sender_type": 0}, 400},
		{map[string]any{"body": "x", "sender_type": 5}, 400},
	} {
		if rec := request(t, env, http.MethodPost, path+"/messages", tc.body); rec.Code != tc.code {
			t.Errorf("invalid message %v: got %d %s", tc.body, rec.Code, rec.Body.String())
		}
	}
	if rec := request(t, env, http.MethodPost, path+"/messages", map[string]any{"body": "x"}); rec.Code != http.StatusCreated {
		t.Fatalf("message after invalid input: %d", rec.Code)
	}
	if rec := request(t, env, http.MethodGet, "/v1/admin/tickets/"+ticket.ID+"/messages", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("unsupported message method: got %d", rec.Code)
	}
}

func TestDetailMessagesPaginate(t *testing.T) {
	env := setupSupport(t)
	ticket := createTicket(t, env, validCreate("tenant-a"))
	for _, body := range []string{"one", "two", "three"} {
		if rec := request(t, env, http.MethodPost, "/v1/admin/tickets/"+ticket.ID+"/messages", map[string]any{"body": body}); rec.Code != http.StatusCreated {
			t.Fatalf("append message: %d", rec.Code)
		}
	}
	first := decode[testTicket](t, request(t, env, http.MethodGet, "/v1/admin/tickets/"+ticket.ID+"?message_limit=2", nil))
	if len(first.Messages) != 2 || first.Messages[0].Body != "one" || first.NextMessageCursor == "" {
		t.Fatalf("first message page = %+v", first)
	}
	second := decode[testTicket](t, request(t, env, http.MethodGet, "/v1/admin/tickets/"+ticket.ID+"?message_limit=2&message_cursor="+first.NextMessageCursor, nil))
	if len(second.Messages) != 1 || second.Messages[0].Body != "three" || second.NextMessageCursor != "" {
		t.Fatalf("second message page = %+v", second)
	}
	if rec := request(t, env, http.MethodGet, "/v1/admin/tickets/"+ticket.ID+"?message_limit=201", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid message limit = %d, want 400", rec.Code)
	}
}

func TestStateMachineAndTimestamps(t *testing.T) {
	env := setupSupport(t)
	legal := [][2]int{{1, 2}, {1, 3}, {1, 4}, {2, 3}, {2, 4}, {3, 4}, {3, 2}}
	for _, transition := range legal {
		t.Run(fmt.Sprintf("%d_to_%d", transition[0], transition[1]), func(t *testing.T) {
			ticket := createTicket(t, env, validCreate("tenant-a"))
			path := "/v1/admin/tickets/" + ticket.ID
			var originalResolvedAt time.Time
			if transition[0] != 1 {
				rec := request(t, env, http.MethodPatch, path, map[string]any{"status": transition[0]})
				if rec.Code != http.StatusOK {
					t.Fatalf("prepare status: %d %s", rec.Code, rec.Body.String())
				}
				if transition[0] == 3 {
					originalResolvedAt = *decode[testTicket](t, rec).ResolvedAt
				}
			}
			rec := request(t, env, http.MethodPatch, path, map[string]any{"status": transition[1]})
			if rec.Code != http.StatusOK {
				t.Fatalf("legal transition: %d %s", rec.Code, rec.Body.String())
			}
			updated := decode[testTicket](t, rec)
			if updated.Status != transition[1] {
				t.Fatalf("status = %d", updated.Status)
			}
			if transition[1] == 3 && updated.ResolvedAt == nil {
				t.Fatal("resolved_at not set")
			}
			if transition[1] == 4 && updated.ClosedAt == nil {
				t.Fatal("closed_at not set")
			}
			if transition[0] == 3 && transition[1] == 4 {
				if updated.ResolvedAt == nil || !updated.ResolvedAt.Equal(originalResolvedAt) {
					t.Fatalf("close must preserve resolved_at: got %v want %v", updated.ResolvedAt, originalResolvedAt)
				}
			}
			if (transition[0] == 1 || transition[0] == 2) && transition[1] == 4 && updated.ResolvedAt != nil {
				t.Fatalf("close from status %d must keep resolved_at empty: %v", transition[0], updated.ResolvedAt)
			}
			if transition[1] == 2 {
				if updated.ResolvedAt != nil || updated.ClosedAt != nil {
					t.Fatalf("reopen must clear timestamps: %+v", updated)
				}
			}
		})
	}
	illegal := [][2]int{{1, 1}, {2, 1}, {2, 2}, {3, 1}, {3, 3}, {4, 1}, {4, 2}, {4, 3}, {4, 4}}
	for _, transition := range illegal {
		t.Run(fmt.Sprintf("reject_%d_to_%d", transition[0], transition[1]), func(t *testing.T) {
			ticket := createTicket(t, env, validCreate("tenant-a"))
			path := "/v1/admin/tickets/" + ticket.ID
			if transition[0] != 1 {
				if rec := request(t, env, http.MethodPatch, path, map[string]any{"status": transition[0]}); rec.Code != http.StatusOK {
					t.Fatalf("prepare status: %d", rec.Code)
				}
			}
			if rec := request(t, env, http.MethodPatch, path, map[string]any{"status": transition[1]}); rec.Code != http.StatusConflict {
				t.Fatalf("illegal transition got %d %s", rec.Code, rec.Body.String())
			}
			detail := decode[testTicket](t, request(t, env, http.MethodGet, path, nil))
			if detail.Status != transition[0] {
				t.Fatalf("rejected transition changed status to %d", detail.Status)
			}
		})
	}
	for _, body := range []map[string]any{{}, {"status": 0}, {"status": 5}, {"status": "2"}} {
		ticket := createTicket(t, env, validCreate("tenant-a"))
		if rec := request(t, env, http.MethodPatch, "/v1/admin/tickets/"+ticket.ID, body); rec.Code != http.StatusBadRequest {
			t.Errorf("invalid patch %v: got %d %s", body, rec.Code, rec.Body.String())
		}
	}
}

func TestClosedTicketRejectsMessages(t *testing.T) {
	env := setupSupport(t)
	ticket := createTicket(t, env, validCreate("tenant-a"))
	path := "/v1/admin/tickets/" + ticket.ID
	if rec := request(t, env, http.MethodPatch, path, map[string]any{"status": 4}); rec.Code != http.StatusOK {
		t.Fatalf("close: %d %s", rec.Code, rec.Body.String())
	}
	if rec := request(t, env, http.MethodPost, path+"/messages", map[string]any{"body": "late"}); rec.Code != http.StatusConflict {
		t.Fatalf("message on closed ticket: %d %s", rec.Code, rec.Body.String())
	}
	detail := decode[testTicket](t, request(t, env, http.MethodGet, path, nil))
	if len(detail.Messages) != 0 {
		t.Fatalf("rejected message persisted: %+v", detail.Messages)
	}
}

func TestNotFoundAndMethodErrors(t *testing.T) {
	env := setupSupport(t)
	for _, tc := range []struct {
		method string
		path   string
		body   map[string]any
	}{
		{http.MethodGet, "/v1/admin/tickets/missing", nil},
		{http.MethodPatch, "/v1/admin/tickets/missing", map[string]any{"status": 2}},
		{http.MethodPost, "/v1/admin/tickets/missing/messages", map[string]any{"body": "x"}},
	} {
		if rec := request(t, env, tc.method, tc.path, tc.body); rec.Code != http.StatusNotFound {
			t.Errorf("%s %s: got %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
	if rec := request(t, env, http.MethodDelete, "/v1/admin/tickets/x", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("unsupported method: %d", rec.Code)
	}
}

func TestRequestFieldLimits(t *testing.T) {
	env := setupSupport(t)
	ticket := createTicket(t, env, validCreate("tenant-a"))
	path := "/v1/admin/tickets/" + ticket.ID
	for _, tc := range []struct {
		field string
		limit int
	}{
		{"tenant_id", 128}, {"user_id", 128}, {"subject", 200}, {"description", 10000},
	} {
		t.Run("create_"+tc.field, func(t *testing.T) {
			for _, over := range []bool{false, true} {
				body := validCreate("tenant-a")
				body[tc.field] = strings.Repeat("a", tc.limit)
				want := http.StatusCreated
				if over {
					body[tc.field] = strings.Repeat("a", tc.limit) + "界"
					want = http.StatusBadRequest
				}
				rec := request(t, env, http.MethodPost, "/v1/admin/tickets", body)
				if rec.Code != want {
					t.Errorf("over=%v: got %d %s, want %d", over, rec.Code, rec.Body.String(), want)
				}
			}
		})
	}
	for _, tc := range []struct {
		field string
		limit int
	}{
		{"sender_id", 128}, {"body", 10000},
	} {
		t.Run("message_"+tc.field, func(t *testing.T) {
			for _, over := range []bool{false, true} {
				body := map[string]any{"body": "x", tc.field: strings.Repeat("a", tc.limit)}
				want := http.StatusCreated
				if over {
					body[tc.field] = strings.Repeat("a", tc.limit) + "界"
					want = http.StatusBadRequest
				}
				rec := request(t, env, http.MethodPost, path+"/messages", body)
				if rec.Code != want {
					t.Errorf("over=%v: got %d %s, want %d", over, rec.Code, rec.Body.String(), want)
				}
			}
		})
	}
	for _, tenantID := range []string{strings.Repeat("t", 129), strings.Repeat("%20", 128) + "t"} {
		if rec := request(t, env, http.MethodGet, "/v1/admin/tickets?tenant_id="+tenantID, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("list tenant_id limit: got %d %s", rec.Code, rec.Body.String())
		}
	}
	for _, tc := range []struct {
		method string
		path   string
		body   map[string]any
	}{
		{http.MethodPost, "/v1/admin/tickets", validCreate("tenant-a")},
		{http.MethodPatch, path, map[string]any{"status": 2}},
		{http.MethodPost, path + "/messages", map[string]any{"body": "x"}},
	} {
		body, err := json.Marshal(tc.body)
		if err != nil {
			t.Fatal(err)
		}
		body = append(body, []byte(strings.Repeat(" ", 1<<20))...)
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(string(body)))
		rec := httptest.NewRecorder()
		env.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("oversized %s %s: got %d", tc.method, tc.path, rec.Code)
		}
	}
}

func TestDatabaseErrorDoesNotExposeDetails(t *testing.T) {
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	rec := httptest.NewRecorder()
	secret := &pgconn.PgError{Message: "secret-tenant-and-ticket-identifiers"}
	(&Store{}).databaseError(rec, "append message", secret)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "internal_error") {
		t.Fatalf("response = %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "secret-tenant") || strings.Contains(logs.String(), "secret-tenant") {
		t.Fatalf("database details leaked: logs=%q response=%s", logs.String(), rec.Body.String())
	}
	if !strings.Contains(logs.String(), "append message") {
		t.Fatalf("operation missing from logs: %q", logs.String())
	}
}

func TestMigrationIndexesUnfilteredList(t *testing.T) {
	env := setupSupport(t)
	var definition string
	if err := env.pool.QueryRow(context.Background(), `SELECT indexdef FROM pg_indexes WHERE schemaname = 'adm_support' AND tablename = 'tickets' AND indexname = 'idx_tickets_tenant_created'`).Scan(&definition); err != nil {
		t.Fatalf("missing tenant/created list index: %v", err)
	}
	if !strings.Contains(definition, "(tenant_id, created_at DESC, id DESC)") {
		t.Fatalf("index does not match list order: %s", definition)
	}
}

func TestAppendMessageTimestampAfterLockWait(t *testing.T) {
	env := setupSupport(t)
	ticket := createTicket(t, env, validCreate("tenant-a"))
	path := "/v1/admin/tickets/" + ticket.ID
	ctx := context.Background()
	locker, err := env.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Release()
	tx, err := locker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT id FROM adm_support.tickets WHERE id = $1 FOR UPDATE`, ticket.ID); err != nil {
		t.Fatal(err)
	}
	codes := make(chan int, 1)
	go func() {
		codes <- request(t, env, http.MethodPost, path+"/messages", map[string]any{"body": "queued"}).Code
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var waiting bool
		err := env.pool.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity WHERE datname = current_database()
			AND wait_event_type = 'Lock' AND query LIKE '%FOR UPDATE%')`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("append message did not wait for ticket lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := tx.Exec(ctx, `UPDATE adm_support.tickets SET updated_at = '2020-01-01T00:00:00Z' WHERE id = $1`, ticket.ID); err != nil {
		t.Fatal(err)
	}
	releasedAt := time.Now().UTC()
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if code := <-codes; code != http.StatusCreated {
		t.Fatalf("append message: %d", code)
	}
	detail := decode[testTicket](t, request(t, env, http.MethodGet, path, nil))
	if detail.UpdatedAt.Before(releasedAt) {
		t.Fatalf("updated_at=%s predates lock release %s (SQL transaction clock)", detail.UpdatedAt, releasedAt)
	}
}

func TestMigrationSchemaAndCursorValidation(t *testing.T) {
	env := setupSupport(t)
	for _, schema := range []string{strings.Repeat("a", 64), strings.Repeat("a", 80)} {
		if _, err := NewStore(env.pool, schema); err == nil {
			t.Errorf("NewStore accepted schema longer than 63 bytes: %q", schema)
		}
	}
	payload, err := json.Marshal(ticketCursor{CreatedAt: time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC), ID: "01J"})
	if err != nil {
		t.Fatal(err)
	}
	cursor := base64.RawURLEncoding.EncodeToString(payload)
	if rec := request(t, env, http.MethodGet, "/v1/admin/tickets?tenant_id=tenant-a&cursor="+cursor, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("year zero cursor: got %d %s", rec.Code, rec.Body.String())
	}
}

// Minimal transaction doubles verify the detail query protocol without timing races.
type detailPool struct {
	tx         *detailTx
	beginCalls int
	poolReads  int
}

func (p *detailPool) BeginTx(_ context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	p.beginCalls++
	p.tx.options = options
	return p.tx, nil
}
func (p *detailPool) Query(context.Context, string, ...any) (pgx.Rows, error) {
	p.poolReads++
	return nil, errors.New("detail reads must use the transaction")
}
func (p *detailPool) QueryRow(context.Context, string, ...any) pgx.Row {
	p.poolReads++
	return errorRow{}
}

type detailTx struct {
	pgx.Tx
	options  pgx.TxOptions
	ticketID string
	reads    int
}

func (tx *detailTx) Begin(context.Context) (pgx.Tx, error) { return tx, nil }
func (tx *detailTx) Rollback(context.Context) error        { return nil }
func (tx *detailTx) Commit(context.Context) error          { return nil }
func (tx *detailTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("unexpected exec")
}
func (tx *detailTx) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	tx.reads++
	if tx.reads == 1 {
		return ticketRow{id: tx.ticketID}
	}
	return errorRow{}
}
func (tx *detailTx) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	tx.reads++
	return &detailRows{}, nil
}

type ticketRow struct{ id string }

func (r ticketRow) Scan(dest ...any) error {
	*dest[0].(*string) = r.id
	*dest[1].(*string) = "T" + r.id
	*dest[2].(*string) = "tenant-a"
	*dest[3].(*string) = "user-1"
	*dest[4].(*string) = "deposit"
	*dest[5].(*int) = 1
	*dest[6].(*int) = 2
	*dest[7].(*string) = "subject"
	*dest[8].(*string) = "description"
	*dest[11].(*time.Time) = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	*dest[12].(*time.Time) = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	return nil
}

type detailRows struct{ read bool }

func (r *detailRows) Close()                                       {}
func (r *detailRows) Err() error                                   { return nil }
func (r *detailRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *detailRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *detailRows) Next() bool {
	if r.read {
		return false
	}
	r.read = true
	return true
}
func (r *detailRows) Values() ([]any, error) { return nil, nil }
func (r *detailRows) RawValues() [][]byte    { return nil }
func (r *detailRows) Conn() *pgx.Conn        { return nil }
func (r *detailRows) TypeMap() *pgtype.Map   { return nil }
func (r *detailRows) Scan(dest ...any) error {
	*dest[0].(*int64) = 1
	*dest[1].(*string) = "ticket-id"
	*dest[2].(*int) = 2
	*dest[4].(*string) = "message"
	*dest[5].(*bool) = false
	*dest[6].(*time.Time) = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	return nil
}

type errorRow struct{}

func (errorRow) Scan(...any) error { return errors.New("unexpected row") }

func TestGetTicketUsesReadOnlyRepeatableReadTransaction(t *testing.T) {
	tx := &detailTx{ticketID: "ticket-id"}
	pool := &detailPool{tx: tx}
	store := &Store{pool: pool, schema: "adm_support"}
	req := httptest.NewRequest(http.MethodGet, "/v1/admin/tickets/ticket-id", nil)
	req.SetPathValue("id", "ticket-id")
	rec := httptest.NewRecorder()
	store.getTicket(rec, req)
	if rec.Code != http.StatusOK || tx.reads != 2 {
		t.Fatalf("detail = %d %s, reads=%d", rec.Code, rec.Body.String(), tx.reads)
	}
	if pool.beginCalls != 1 || pool.poolReads != 0 {
		t.Fatalf("begins=%d pool reads=%d", pool.beginCalls, pool.poolReads)
	}
	if tx.options.IsoLevel != pgx.RepeatableRead || tx.options.AccessMode != pgx.ReadOnly {
		t.Fatalf("detail transaction options = %+v", tx.options)
	}
}

func TestConcurrentTransitionsSerialize(t *testing.T) {
	env := setupSupport(t)
	ticket := createTicket(t, env, validCreate("tenant-a"))
	path := "/v1/admin/tickets/" + ticket.ID
	var wg sync.WaitGroup
	codes := make(chan int, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes <- request(t, env, http.MethodPatch, path, map[string]any{"status": 2}).Code
		}()
	}
	wg.Wait()
	close(codes)
	counts := map[int]int{}
	for code := range codes {
		counts[code]++
	}
	if counts[http.StatusOK] != 1 || counts[http.StatusConflict] != 1 {
		t.Fatalf("concurrent transitions: %v", counts)
	}
	detail := decode[testTicket](t, request(t, env, http.MethodGet, path, nil))
	if detail.Status != 2 || detail.Messages != nil && len(detail.Messages) != 0 {
		t.Fatalf("final state: %+v", detail)
	}
}
