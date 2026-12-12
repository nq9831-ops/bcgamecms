package report

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bcgame/internal/api"

	"github.com/jackc/pgx/v5/pgxpool"
)

const telemetryTestSchema = "w65_telemetry"

func setupTelemetry(t *testing.T, rates map[string]float64) (*TelemetryStore, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = testDSN
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = telemetryTestSchema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q;`, telemetryTestSchema, telemetryTestSchema)); err != nil {
		pool.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE;`, telemetryTestSchema))
		pool.Close()
	})
	for _, name := range []string{"003_telemetry_ods.sql", "006_telemetry_schema.sql"} {
		body, err := os.ReadFile(filepath.Join("..", "..", "db", "report", "migrations", name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	store, err := NewTelemetryStore(pool, TelemetryConfig{
		ReportSchema: telemetryTestSchema,
		SampleRates:  rates,
		MaxClockSkew: 5 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	return store, pool
}

func telemetryEvent(name, eventID string) map[string]any {
	return map[string]any{
		"event_id":       eventID,
		"event_name":     name,
		"schema_version": 1,
		"device_id":      "dev-1",
		"session_id":     "sess-1",
		// Microsecond precision: pgx truncates timestamptz to microseconds, and
		// nanosecond wall clocks (Linux CI) would never round-trip equal.
		"ts_client":   time.Now().UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano),
		"page":        "/bets",
		"module":      "betslip",
		"platform":    "h5",
		"app_version": "1.2.3",
		"locale":      "zh-CN",
		"currency":    "CNY",
		"user_id":     "u-1",
		"attributes":  map[string]any{},
	}
}

func postTelemetry(t *testing.T, store *TelemetryStore, ctx context.Context, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	store.RegisterTelemetryRoutes(mux)
	req := httptest.NewRequest(http.MethodPost, "/v1/telemetry/events", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func telemetryIdentity() context.Context {
	return api.WithIdentity(context.Background(), api.Identity{TenantID: "t1", UserID: "u-1"})
}

func telemetryCount(t *testing.T, pool *pgxpool.Pool, eventName string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM report_ods_events WHERE tenant_id='t1' AND event_name=$1`, eventName).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTelemetryIngestDedupesByEventID(t *testing.T) {
	store, pool := setupTelemetry(t, nil)
	event := telemetryEvent("bet_submit", "evt-dup")
	rec := postTelemetry(t, store, telemetryIdentity(), map[string]any{
		"events": []any{event, event},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Accepted   int `json:"accepted"`
		Duplicates int `json:"duplicates"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Accepted != 1 || resp.Duplicates != 1 {
		t.Fatalf("accepted=%d duplicates=%d, want 1/1", resp.Accepted, resp.Duplicates)
	}
	if got := telemetryCount(t, pool, "bet_submit"); got != 1 {
		t.Fatalf("rows=%d, want 1", got)
	}
}

func TestTelemetryIngestRejectsPIIPlaintext(t *testing.T) {
	store, pool := setupTelemetry(t, nil)
	cases := []map[string]any{
		{"phone": "13800001111"},
		{"email": "someone@example.com"},
		{"id_card": "110105199003071234"},
		{"outcome": "contact 13800001111 now"},
	}
	for i, attrs := range cases {
		event := telemetryEvent("bet_submit", fmt.Sprintf("pii-%d", i))
		event["attributes"] = attrs
		rec := postTelemetry(t, store, telemetryIdentity(), map[string]any{"events": []any{event}})
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("case %d: status=%d body=%s", i, rec.Code, rec.Body.String())
		}
	}
	if got := telemetryCount(t, pool, "bet_submit"); got != 0 {
		t.Fatalf("PII rows=%d, want 0", got)
	}
}

func TestTelemetryFundEventsAreNeverSampled(t *testing.T) {
	store, pool := setupTelemetry(t, map[string]float64{
		"bet_submit":       0,
		"deposit_click":    0,
		"withdraw_click":   0,
		"promo_impression": 0,
	})
	events := []any{
		telemetryEvent("bet_submit", "fund-1"),
		telemetryEvent("deposit_click", "fund-2"),
		telemetryEvent("withdraw_click", "fund-3"),
		telemetryEvent("promo_impression", "exposure-1"),
	}
	rec := postTelemetry(t, store, telemetryIdentity(), map[string]any{"events": events})
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	for _, name := range []string{"bet_submit", "deposit_click", "withdraw_click"} {
		var sampled bool
		var source string
		if err := pool.QueryRow(context.Background(),
			`SELECT sampled, source FROM report_ods_events WHERE tenant_id='t1' AND event_name=$1`, name).Scan(&sampled, &source); err != nil {
			t.Fatal(err)
		}
		if !sampled {
			t.Fatalf("%s must bypass sampling", name)
		}
		if source != "h5_assist" {
			t.Fatalf("%s source=%q, want h5_assist", name, source)
		}
	}
	if got := telemetryCount(t, pool, "promo_impression"); got != 0 {
		t.Fatalf("sampled exposure rows=%d, want 0", got)
	}
}

func TestTelemetryServerAuthoritativeTimestampAndTrace(t *testing.T) {
	store, pool := setupTelemetry(t, nil)
	ctx := api.WithRequestID(telemetryIdentity(), "req-telemetry-1")
	event := telemetryEvent("bet_submit", "evt-server")
	clientTS := time.Now().UTC().Add(-24 * time.Hour).Format(time.RFC3339Nano)
	event["ts_client"] = clientTS
	event["attributes"] = map[string]any{"ts_server": "2000-01-01T00:00:00Z"}
	rec := postTelemetry(t, store, ctx, map[string]any{"events": []any{event}})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("out-of-window status=%d body=%s", rec.Code, rec.Body.String())
	}
	event = telemetryEvent("bet_submit", "evt-server")
	event["attributes"] = map[string]any{"ts_server": "2000-01-01T00:00:00Z"}
	rec = postTelemetry(t, store, ctx, map[string]any{"events": []any{event}})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("server-only field status=%d body=%s", rec.Code, rec.Body.String())
	}
	event = telemetryEvent("bet_submit", "evt-server")
	rec = postTelemetry(t, store, ctx, map[string]any{"events": []any{event}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var tsServer time.Time
	var tsClient time.Time
	var traceID string
	var source string
	if err := pool.QueryRow(context.Background(),
		`SELECT ts_server, ts_client, trace_id, source FROM report_ods_events WHERE event_id='evt-server'`).Scan(&tsServer, &tsClient, &traceID, &source); err != nil {
		t.Fatal(err)
	}
	if time.Since(tsServer) > time.Minute || time.Until(tsServer) > time.Minute {
		t.Fatalf("ts_server=%s, want server clock", tsServer)
	}
	if !tsClient.Equal(mustTelemetryTime(t, event["ts_client"].(string))) {
		t.Fatalf("ts_client=%s, want original client time", tsClient)
	}
	if traceID != "req-telemetry-1" {
		t.Fatalf("trace_id=%q, want req-telemetry-1", traceID)
	}
	if source != "h5_assist" {
		t.Fatalf("source=%q, want h5_assist", source)
	}
}

func mustTelemetryTime(t *testing.T, raw string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func TestTelemetryIngestValidatesEventNamesAndPayloads(t *testing.T) {
	store, _ := setupTelemetry(t, nil)
	cases := []struct {
		name   string
		mutate func(map[string]any)
		want   int
	}{
		{"unknown event", func(e map[string]any) { e["event_name"] = "unknown_action" }, http.StatusUnprocessableEntity},
		{"missing required", func(e map[string]any) { delete(e, "device_id") }, http.StatusUnprocessableEntity},
		{"unknown attribute", func(e map[string]any) { e["attributes"] = map[string]any{"unexpected": "x"} }, http.StatusUnprocessableEntity},
		{"oversized batch", func(e map[string]any) {}, http.StatusRequestEntityTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			event := telemetryEvent("bet_submit", "evt-validate")
			tc.mutate(event)
			events := []any{event}
			if tc.name == "oversized batch" {
				events = make([]any, 21)
				for i := range events {
					events[i] = telemetryEvent("bet_submit", fmt.Sprintf("evt-big-%d", i))
				}
			}
			rec := postTelemetry(t, store, telemetryIdentity(), map[string]any{"events": events})
			if rec.Code != tc.want {
				t.Fatalf("status=%d body=%s, want %d", rec.Code, rec.Body.String(), tc.want)
			}
		})
	}
}

func TestTelemetryIdentityComesFromContext(t *testing.T) {
	store, pool := setupTelemetry(t, nil)
	event := telemetryEvent("bet_submit", "evt-identity")
	delete(event, "user_id")
	event["anon_id"] = "anon-1"
	anonCtx := api.WithIdentity(context.Background(), api.Identity{TenantID: "t1"})
	rec := postTelemetry(t, store, anonCtx, map[string]any{"events": []any{event}})
	if rec.Code != http.StatusOK {
		t.Fatalf("anon status=%d body=%s", rec.Code, rec.Body.String())
	}
	var userID *string
	var anonID *string
	if err := pool.QueryRow(context.Background(),
		`SELECT user_id, anon_id FROM report_ods_events WHERE event_id='evt-identity'`).Scan(&userID, &anonID); err != nil {
		t.Fatal(err)
	}
	if userID != nil || anonID == nil || *anonID != "anon-1" {
		t.Fatalf("identity user=%v anon=%v", userID, anonID)
	}

	spoofed := telemetryEvent("bet_submit", "evt-spoof")
	spoofed["user_id"] = "someone-else"
	req := httptest.NewRequest(http.MethodPost, "/v1/telemetry/events?user_id=attacker&tenant_id=t2", strings.NewReader(`{}`))
	req = req.WithContext(telemetryIdentity())
	raw, _ := json.Marshal(map[string]any{"events": []any{spoofed}})
	req.Body = io.NopCloser(bytes.NewReader(raw))
	mux := http.NewServeMux()
	store.RegisterTelemetryRoutes(mux)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("spoof status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestTelemetrySchemaMigrationSeedsDefinitions(t *testing.T) {
	_, pool := setupTelemetry(t, nil)
	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM telemetry_schemas WHERE status=1`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n < 8 {
		t.Fatalf("seeded schemas=%d, want at least 8", n)
	}
	var attrs []byte
	if err := pool.QueryRow(context.Background(),
		`SELECT attributes::text FROM telemetry_schemas WHERE event_name='cms_content_impression' AND schema_version=1`).Scan(&attrs); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(attrs), "content_id") {
		t.Fatalf("cms schema attributes=%s, want content_id", attrs)
	}
}

func TestTelemetryEmitCMSUsesSharedODSAndSchema(t *testing.T) {
	store, pool := setupTelemetry(t, nil)
	ctx := context.Background()
	if err := store.EmitCMS(ctx, "t1", "cms_content_click", "u-1", "dev-1", "/promo", "banner",
		map[string]any{"content_id": "content-1", "action": "click"}); err != nil {
		t.Fatal(err)
	}
	var source string
	var attrs []byte
	if err := pool.QueryRow(ctx,
		`SELECT source, attributes::text FROM report_ods_events WHERE tenant_id='t1' AND event_name='cms_content_click'`).Scan(&source, &attrs); err != nil {
		t.Fatal(err)
	}
	if source != "cms" || !strings.Contains(string(attrs), "content_id") {
		t.Fatalf("cms row source=%q attrs=%s", source, attrs)
	}
	if err := store.EmitCMS(ctx, "t1", "unknown_action", "u-1", "dev-1", "/promo", "banner", nil); err == nil {
		t.Fatal("expected unknown CMS event to be rejected")
	}
}
