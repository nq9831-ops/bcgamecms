package support

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"bcgame/internal/api"
	"github.com/jackc/pgx/v5/pgxpool"
)

const w61TestDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"

var w61SchemaSeq uint64

func apiIdentity(tenantID, userID string) api.Identity {
	return api.Identity{TenantID: tenantID, UserID: userID}
}

func w61TimePtr(value time.Time) *time.Time {
	return &value
}

type w61Env struct {
	pool    *pgxpool.Pool
	schema  string
	store   *Store
	service *UserService
	mux     *http.ServeMux
	config  Config
}

func w61Config() Config {
	cfg := DefaultConfig()
	cfg.Calendar = WorkCalendar{
		Location:  time.UTC,
		WorkStart: 9 * 60,
		WorkEnd:   18 * 60,
		Workdays: map[time.Weekday]bool{
			time.Monday: true, time.Tuesday: true, time.Wednesday: true,
			time.Thursday: true, time.Friday: true,
		},
	}
	return cfg
}

func setupW61(t *testing.T) *w61Env {
	t.Helper()
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(w61TestDSN)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("w61_%d", atomic.AddUint64(&w61SchemaSeq, 1))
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
	for _, path := range []string{
		"../../db/support/migrations/001_tickets.sql",
		"../../db/support/migrations/002_cs_schema.sql",
		"../../db/support/migrations/004_cs_ticket_faq.sql",
	} {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", path, err)
		}
	}
	store, err := NewStore(pool, schema)
	if err != nil {
		t.Fatal(err)
	}
	conf := w61Config()
	service, err := NewUserService(pool, schema, conf)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	store.RegisterRoutes(mux)
	store.RegisterUserRoutes(mux)
	return &w61Env{pool: pool, schema: schema, store: store, service: service, mux: mux, config: conf}
}

func w61Request(t *testing.T, env *w61Env, identity api.Identity, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	if identity.TenantID != "" || identity.UserID != "" {
		req = req.WithContext(api.WithIdentity(req.Context(), identity))
	}
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, req)
	return rec
}

type w61Ticket struct {
	ID                 string     `json:"id"`
	TicketNo           string     `json:"ticket_no"`
	TenantID           string     `json:"tenant_id"`
	UserID             string     `json:"user_id"`
	Type               string     `json:"type"`
	Status             int        `json:"status"`
	Priority           int        `json:"priority"`
	Subject            string     `json:"subject"`
	PriorityDowngraded bool       `json:"priority_downgraded"`
	Notice             string     `json:"notice"`
	SLAFirstResponseAt *time.Time `json:"sla_first_response_at"`
	SLAResolveAt       *time.Time `json:"sla_resolve_at"`
	Messages           []struct {
		ID         int64   `json:"id"`
		Body       string  `json:"body"`
		IsInternal bool    `json:"is_internal"`
		SenderID   *string `json:"sender_id"`
	} `json:"messages"`
}

type w61Error struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func w61Decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(rec.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode %d %q: %v", rec.Code, rec.Body.String(), err)
	}
	return value
}

func w61CreateUserTicket(t *testing.T, env *w61Env, identity api.Identity, body map[string]any) w61Ticket {
	t.Helper()
	rec := w61Request(t, env, identity, http.MethodPost, "/v1/support/tickets", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create user ticket: %d %s", rec.Code, rec.Body.String())
	}
	return w61Decode[w61Ticket](t, rec)
}

func w61ValidCreate() map[string]any {
	return map[string]any{
		"tenant_id": "tenant-a", "user_id": "spoofed", "type": "deposit",
		"priority": 2, "subject": "充值未到账", "description": "请核查",
	}
}
