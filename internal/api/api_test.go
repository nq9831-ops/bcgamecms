package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body %q: %v", rec.Body.String(), err)
	}
	return body
}

func TestWriteErrorEnvelopeHasFixedFields(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/v1/me", nil)
	req = req.WithContext(WithRequestID(req.Context(), "req-12345678"))
	rec := httptest.NewRecorder()

	WriteError(rec, req, http.StatusBadRequest, CodeBadRequest, "bad input")

	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content-type = %q", ct)
	}
	body := decodeBody(t, rec)
	for _, key := range []string{"code", "message", "request_id"} {
		if _, ok := body[key]; !ok {
			t.Fatalf("error envelope missing %q: %s", key, rec.Body.String())
		}
	}
	if body["code"] != CodeBadRequest || body["message"] != "bad input" || body["request_id"] != "req-12345678" {
		t.Fatalf("unexpected envelope: %v", body)
	}
	if len(body) != 3 {
		t.Fatalf("error envelope must only contain code/message/request_id, got %v", body)
	}
}

func TestWriteErrorGeneratesRequestIDWhenAbsent(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/v1/me", nil)
	rec := httptest.NewRecorder()

	WriteError(rec, req, http.StatusInternalServerError, CodeInternal, "internal error")

	body := decodeBody(t, rec)
	if id, _ := body["request_id"].(string); id == "" {
		t.Fatalf("request_id must be generated, got %v", body)
	}
}

func TestWriteDataEnvelope(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/v1/me", nil)
	req = req.WithContext(WithRequestID(req.Context(), "req-abcdefgh"))
	rec := httptest.NewRecorder()

	WriteData(rec, req, http.StatusOK, map[string]string{"user_id": "u1"})

	body := decodeBody(t, rec)
	data, ok := body["data"].(map[string]any)
	if !ok || data["user_id"] != "u1" {
		t.Fatalf("unexpected data: %v", body)
	}
	meta, ok := body["meta"].(map[string]any)
	if !ok || meta["request_id"] != "req-abcdefgh" {
		t.Fatalf("unexpected meta: %v", body)
	}
	if _, ok := meta["server_time"].(string); !ok {
		t.Fatalf("meta.server_time missing: %v", body)
	}
}

func TestWritePageEnvelope(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/v1/tables/t1/rounds", nil)
	rec := httptest.NewRecorder()

	WritePage(rec, req, []string{"r1"}, "cursor-next", true)

	body := decodeBody(t, rec)
	meta := body["meta"].(map[string]any)
	if meta["next_cursor"] != "cursor-next" || meta["has_more"] != true {
		t.Fatalf("unexpected page meta: %v", body)
	}
}

func TestWriteAPIError(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/v1/me", nil)
	rec := httptest.NewRecorder()

	WriteAPIError(rec, req, &APIError{Status: http.StatusConflict, Code: CodeConflict, Message: "duplicate"})

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d", rec.Code)
	}
	if body := decodeBody(t, rec); body["code"] != CodeConflict {
		t.Fatalf("unexpected body: %v", body)
	}
}

func TestWriteAPIErrorHidesUnknownErrors(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/v1/me", nil)
	rec := httptest.NewRecorder()

	WriteAPIError(rec, req, errors.New("sql: password=secret"))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", rec.Code)
	}
	body := decodeBody(t, rec)
	if strings.Contains(rec.Body.String(), "password=secret") {
		t.Fatalf("internal details leaked: %s", rec.Body.String())
	}
	if body["code"] != CodeInternal || body["message"] != "internal error" {
		t.Fatalf("unexpected body: %v", body)
	}
}

func TestRequestIDMiddlewareGeneratesAndPropagates(t *testing.T) {
	var seen string
	handler := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = RequestIDFromContext(r.Context())
		w.WriteHeader(http.StatusNoContent)
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	if seen == "" {
		t.Fatal("request id must be visible to handlers")
	}
	if got := rec.Header().Get(RequestIDHeader); got != seen {
		t.Fatalf("response header %q != context id %q", got, seen)
	}
}

func TestRequestIDMiddlewareKeepsValidClientID(t *testing.T) {
	handler := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set(RequestIDHeader, "client-request-01")

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if got := rec.Header().Get(RequestIDHeader); got != "client-request-01" {
		t.Fatalf("client request id not preserved, got %q", got)
	}
}

func TestRequestIDMiddlewareReplacesMalformedClientID(t *testing.T) {
	handler := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set(RequestIDHeader, "bad id\ninjected")

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	got := rec.Header().Get(RequestIDHeader)
	if got == "" || strings.ContainsAny(got, " \n") {
		t.Fatalf("malformed request id accepted: %q", got)
	}
}

func TestRecoverMiddlewareWritesEnvelope(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	handler := RequestID(Recover(logger, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	})))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/me", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", rec.Code)
	}
	body := decodeBody(t, rec)
	if body["code"] != CodeInternal || body["request_id"] == "" {
		t.Fatalf("unexpected body: %v", body)
	}
	if !strings.Contains(buf.String(), "panic") {
		t.Fatalf("panic was not logged: %s", buf.String())
	}
}

func TestRecoverMiddlewareKeepsWrittenResponse(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil))
	handler := Recover(logger, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte("accepted"))
		panic("late boom")
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/bets", nil))

	if rec.Code != http.StatusAccepted || rec.Body.String() != "accepted" {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestLoggingMiddlewareRecordsRequestID(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	handler := RequestID(Logging(logger, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/me?secret=1", nil))

	out := buf.String()
	if !strings.Contains(out, "request_id") || !strings.Contains(out, "status") {
		t.Fatalf("log line missing fields: %s", out)
	}
	if strings.Contains(out, "secret=1") {
		t.Fatalf("query string must not be logged: %s", out)
	}
}

func TestClientIP(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.9:4567"
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	if got := ClientIP(req); got != "203.0.113.9" {
		t.Fatalf("client ip = %q, want remote addr host", got)
	}
}

func TestLimiterBurstAndRefill(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	limiter := NewLimiter(RateLimitConfig{
		Tenant: RateLimit{RatePerSecond: 1, Burst: 10},
		User:   RateLimit{RatePerSecond: 1, Burst: 10},
		IP:     RateLimit{RatePerSecond: 1, Burst: 2},
	})
	limiter.now = func() time.Time { return now }

	for i := 0; i < 2; i++ {
		if d := limiter.Allow("", "", "1.2.3.4"); !d.Allowed {
			t.Fatalf("request %d must be allowed: %+v", i+1, d)
		}
	}
	denied := limiter.Allow("", "", "1.2.3.4")
	if denied.Allowed {
		t.Fatal("third request must be rate limited")
	}
	if denied.RetryAfter < time.Second {
		t.Fatalf("retry after = %v, want >= 1s", denied.RetryAfter)
	}

	now = now.Add(2 * time.Second)
	if d := limiter.Allow("", "", "1.2.3.4"); !d.Allowed {
		t.Fatalf("bucket must refill, got %+v", d)
	}
}

func TestLimiterDimensionsAreIndependent(t *testing.T) {
	limiter := NewLimiter(RateLimitConfig{
		Tenant: RateLimit{RatePerSecond: 0.001, Burst: 1},
		User:   RateLimit{RatePerSecond: 100, Burst: 100},
		IP:     RateLimit{RatePerSecond: 100, Burst: 100},
	})
	if d := limiter.Allow("t1", "u1", "1.1.1.1"); !d.Allowed {
		t.Fatalf("first tenant request denied: %+v", d)
	}
	if d := limiter.Allow("t1", "u2", "1.1.1.2"); d.Allowed {
		t.Fatal("tenant bucket must be shared across users")
	}
	if d := limiter.Allow("t2", "u3", "1.1.1.3"); !d.Allowed {
		t.Fatalf("other tenant denied: %+v", d)
	}
}

func TestLimiterMiddlewareWrites429(t *testing.T) {
	limiter := NewLimiter(RateLimitConfig{
		Tenant: RateLimit{RatePerSecond: 100, Burst: 100},
		User:   RateLimit{RatePerSecond: 0.001, Burst: 1},
		IP:     RateLimit{RatePerSecond: 0.001, Burst: 1},
	})
	handler := RequestID(limiter.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		WriteData(w, r, http.StatusOK, "ok")
	})))

	call := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/v1/me", nil)
		req = req.WithContext(WithIdentity(req.Context(), Identity{TenantID: "t1", UserID: "u1"}))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	if rec := call(); rec.Code != http.StatusOK {
		t.Fatalf("first request status = %d", rec.Code)
	}
	rec := call()
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second request status = %d, want 429", rec.Code)
	}
	for _, header := range []string{"Retry-After", "X-RateLimit-Limit", "X-RateLimit-Remaining", "X-RateLimit-Reset"} {
		if rec.Header().Get(header) == "" {
			t.Fatalf("429 must carry %s", header)
		}
	}
	if rec.Header().Get("X-RateLimit-Limit") != "1" || rec.Header().Get("X-RateLimit-Remaining") != "0" {
		t.Fatalf("unexpected rate-limit headers: limit=%q remaining=%q",
			rec.Header().Get("X-RateLimit-Limit"), rec.Header().Get("X-RateLimit-Remaining"))
	}
	body := decodeBody(t, rec)
	if body["code"] != CodeRateLimited || body["request_id"] == "" {
		t.Fatalf("unexpected 429 envelope: %v", body)
	}
}

func TestParsePage(t *testing.T) {
	cases := []struct {
		query      string
		wantLimit  int
		wantCursor string
		wantErr    bool
	}{
		{"", 100, "", false},
		{"?limit=1", 1, "", false},
		{"?limit=500&cursor=abc", 500, "abc", false},
		{"?limit=501", 0, "", true},
		{"?limit=0", 0, "", true},
		{"?limit=abc", 0, "", true},
		{"?cursor=" + strings.Repeat("x", 129), 0, "", true},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/v1/tables/t1/rounds"+tc.query, nil)
		page, err := ParsePage(req)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("%q: expected error", tc.query)
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest {
				t.Fatalf("%q: error must be a 400 APIError, got %v", tc.query, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%q: unexpected error %v", tc.query, err)
		}
		if page.Limit != tc.wantLimit || page.Cursor != tc.wantCursor {
			t.Fatalf("%q: page = %+v", tc.query, page)
		}
	}
}
