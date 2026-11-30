package gateway

import (
	"bytes"
	"crypto/sha256"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"bcgame/internal/api"
)

func registerTokenPair(t *testing.T, env *testEnv, username string) (access, refresh, userID string) {
	t.Helper()
	rec := env.request(t, http.MethodPost, "/v1/auth/register", map[string]any{
		"username": username, "password": "Str0ng!Passw0rd",
	}, "", map[string]string{"Idempotency-Key": "register-" + username})
	if rec.Code != http.StatusCreated {
		t.Fatalf("register status = %d body=%s", rec.Code, rec.Body.String())
	}
	data := decodeData(t, rec)
	access, _ = data["access_token"].(string)
	refresh, _ = data["refresh_token"].(string)
	userID, _ = data["user_id"].(string)
	if access == "" || refresh == "" || access == refresh || userID == "" {
		t.Fatalf("register token pair = %#v", data)
	}
	if data["token_type"] != "Bearer" || data["expires_in"] != float64(900) {
		t.Fatalf("register token metadata = %#v", data)
	}
	return access, refresh, userID
}

func loginTokenPair(t *testing.T, env *testEnv, username string) (access, refresh string) {
	t.Helper()
	rec := env.request(t, http.MethodPost, "/v1/auth/login", map[string]any{
		"username": username, "password": "Str0ng!Passw0rd",
	}, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("login status = %d body=%s", rec.Code, rec.Body.String())
	}
	data := decodeData(t, rec)
	access, _ = data["access_token"].(string)
	refresh, _ = data["refresh_token"].(string)
	if access == "" || refresh == "" || access == refresh {
		t.Fatalf("login token pair = %#v", data)
	}
	if data["token_type"] != "Bearer" || data["expires_in"] != float64(900) {
		t.Fatalf("login token metadata = %#v", data)
	}
	return access, refresh
}

func captureGatewayLogs(t *testing.T, env *testEnv) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	env.opts.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	server, err := NewServer(env.opts)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	env.server = server
	return &logs
}

func TestRegistrationIssuesPersistedAccessAndRefreshTokens(t *testing.T) {
	env := newTestEnv(t, testConfig())
	access, refresh, userID := registerTokenPair(t, env, "alice")

	gotUser, err := env.opts.Auth.ValidateAccessToken(env.ctx, access)
	if err != nil || gotUser != userID {
		t.Fatalf("validate access = %q, %v; want %q", gotUser, err, userID)
	}
	if _, err := env.opts.Auth.ValidateAccessToken(env.ctx, refresh); err == nil {
		t.Fatal("refresh token was accepted as an access token")
	}
	var accessRows, refreshRows int
	if err := env.authPool.QueryRow(env.ctx,
		`SELECT count(*) FILTER (WHERE kind=1), count(*) FILTER (WHERE kind=2) FROM session_tokens WHERE user_id=$1`,
		userID).Scan(&accessRows, &refreshRows); err != nil {
		t.Fatalf("count token rows: %v", err)
	}
	if accessRows != 1 || refreshRows != 1 {
		t.Fatalf("token rows = %d/%d, want 1/1", accessRows, refreshRows)
	}
}

func TestRefreshRotatesTokensAndReplayRevokesFamily(t *testing.T) {
	env := newTestEnv(t, testConfig())
	logs := captureGatewayLogs(t, env)
	access, refresh, _ := registerTokenPair(t, env, "alice")

	rec := env.request(t, http.MethodPost, "/v1/auth/refresh", map[string]any{"refresh_token": refresh}, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh status = %d body=%s", rec.Code, rec.Body.String())
	}
	data := decodeData(t, rec)
	newAccess, _ := data["access_token"].(string)
	newRefresh, _ := data["refresh_token"].(string)
	if newAccess == "" || newRefresh == "" || newAccess == access || newRefresh == refresh {
		t.Fatalf("rotated token pair = %#v", data)
	}
	if data["token_type"] != "Bearer" || data["expires_in"] != float64(900) {
		t.Fatalf("refresh metadata = %#v", data)
	}
	if rec := env.request(t, http.MethodGet, "/v1/me", nil, newAccess, nil); rec.Code != http.StatusOK {
		t.Fatalf("new access status = %d body=%s", rec.Code, rec.Body.String())
	}

	rec = env.request(t, http.MethodPost, "/v1/auth/refresh", map[string]any{"refresh_token": refresh}, "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("replay status = %d body=%s", rec.Code, rec.Body.String())
	}
	if code, _, _ := decodeError(t, rec); code != "REFRESH_REUSED" {
		t.Fatalf("replay code = %q, want REFRESH_REUSED", code)
	}
	if rec := env.request(t, http.MethodGet, "/v1/me", nil, newAccess, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("access after replay status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodPost, "/v1/auth/refresh", map[string]any{"refresh_token": newRefresh}, "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("family refresh after replay status = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(logs.String(), "refresh replay detected") {
		t.Fatalf("missing replay security log: %s", logs.String())
	}
	for _, token := range []string{access, refresh, newAccess, newRefresh} {
		if strings.Contains(logs.String(), token) {
			t.Fatal("replay security log leaked token material")
		}
	}
}

func TestRefreshRejectsInvalidTokensUniformly(t *testing.T) {
	env := newTestEnv(t, testConfig())
	access, refresh, _ := registerTokenPair(t, env, "alice")
	if _, err := env.authPool.Exec(env.ctx,
		`UPDATE session_tokens SET expires_at=now()-interval '1 minute' WHERE token_hash=$1`,
		sha256Sum(refresh)); err != nil {
		t.Fatalf("expire refresh: %v", err)
	}

	for _, token := range []string{"unknown", access, refresh} {
		rec := env.request(t, http.MethodPost, "/v1/auth/refresh", map[string]any{"refresh_token": token}, "", nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("refresh %q status = %d body=%s", token, rec.Code, rec.Body.String())
		}
		if code, _, _ := decodeError(t, rec); code != "UNAUTHENTICATED" {
			t.Fatalf("refresh %q code = %q, want UNAUTHENTICATED", token, code)
		}
	}
}

func TestLogoutRevokesFamilyAndIsIdempotent(t *testing.T) {
	env := newTestEnv(t, testConfig())
	logs := captureGatewayLogs(t, env)
	access, refresh, _ := registerTokenPair(t, env, "alice")
	body := map[string]any{"refresh_token": refresh, "access_token": access}

	rec := env.request(t, http.MethodPost, "/v1/auth/logout", body, "", nil)
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("logout = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := env.request(t, http.MethodGet, "/v1/me", nil, access, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("access after logout status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := env.request(t, http.MethodPost, "/v1/auth/refresh", map[string]any{"refresh_token": refresh}, "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("refresh after logout status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodPost, "/v1/auth/logout", body, "", nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("repeated logout status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodPost, "/v1/auth/logout", map[string]any{"refresh_token": "unknown"}, "", nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("unknown logout status = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(logs.String(), "session logout") {
		t.Fatalf("missing logout security log: %s", logs.String())
	}
	for _, token := range []string{access, refresh} {
		if strings.Contains(logs.String(), token) {
			t.Fatal("logout security log leaked token material")
		}
	}
}

func TestLogoutRejectsCrossUserTokenPair(t *testing.T) {
	env := newTestEnv(t, testConfig())
	accessA, _, _ := registerTokenPair(t, env, "alice")
	accessB, refreshB, _ := registerTokenPair(t, env, "bobby")

	rec := env.request(t, http.MethodPost, "/v1/auth/logout", map[string]any{
		"refresh_token": refreshB, "access_token": accessA,
	}, "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("cross-user logout status = %d body=%s", rec.Code, rec.Body.String())
	}
	for _, access := range []string{accessA, accessB} {
		if rec := env.request(t, http.MethodGet, "/v1/me", nil, access, nil); rec.Code != http.StatusOK {
			t.Fatalf("access after rejected logout status = %d body=%s", rec.Code, rec.Body.String())
		}
	}
	if rec := env.request(t, http.MethodPost, "/v1/auth/refresh", map[string]any{"refresh_token": refreshB}, "", nil); rec.Code != http.StatusOK {
		t.Fatalf("refresh after rejected logout status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestBearerAuthenticationRejectsRefreshTokens(t *testing.T) {
	env := newTestEnv(t, testConfig())
	_, refresh, _ := registerTokenPair(t, env, "alice")
	rec := env.request(t, http.MethodGet, "/v1/me", nil, refresh, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("refresh bearer status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAdminRevokeRequiresAdminAndRevokesAllUserSessions(t *testing.T) {
	cfg := testConfig()
	cfg.AdminToken = "admin-secret"
	cfg.AdminActor = "ops"
	env := newTestEnv(t, cfg)
	access1, refresh1, userID := registerTokenPair(t, env, "alice")
	access2, refresh2 := loginTokenPair(t, env, "alice")
	otherAccess, _, _ := registerTokenPair(t, env, "bobby")
	logs := captureGatewayLogs(t, env)

	for _, token := range []string{"", access1, "wrong-admin"} {
		rec := env.request(t, http.MethodPost, "/v1/admin/auth/revoke", map[string]any{"user_id": userID}, token, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("admin revoke token %q status = %d body=%s", token, rec.Code, rec.Body.String())
		}
	}
	rec := env.request(t, http.MethodPost, "/v1/admin/auth/revoke", map[string]any{
		"user_id": userID, "operator_id": "attacker",
	}, cfg.AdminToken, nil)
	if rec.Code != http.StatusOK || decodeData(t, rec)["revoked"] != true {
		t.Fatalf("admin revoke = %d body=%s", rec.Code, rec.Body.String())
	}
	for _, access := range []string{access1, access2} {
		if rec := env.request(t, http.MethodGet, "/v1/me", nil, access, nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("revoked user access status = %d body=%s", rec.Code, rec.Body.String())
		}
	}
	for _, refresh := range []string{refresh1, refresh2} {
		if rec := env.request(t, http.MethodPost, "/v1/auth/refresh", map[string]any{"refresh_token": refresh}, "", nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("revoked user refresh status = %d body=%s", rec.Code, rec.Body.String())
		}
	}
	if rec := env.request(t, http.MethodGet, "/v1/me", nil, otherAccess, nil); rec.Code != http.StatusOK {
		t.Fatalf("other user access status = %d body=%s", rec.Code, rec.Body.String())
	}
	for _, secret := range []string{refresh1, refresh2, access1, otherAccess, cfg.AdminToken, "attacker"} {
		if strings.Contains(logs.String(), secret) {
			t.Fatal("security log leaked token material or trusted a client actor")
		}
	}
	if !strings.Contains(logs.String(), "admin session revoke") || !strings.Contains(logs.String(), "actor=ops") {
		t.Fatalf("missing admin revoke security log with configured actor: %s", logs.String())
	}
}

func TestAdminRevokeBySessionIDRevokesOnlyFamily(t *testing.T) {
	cfg := testConfig()
	cfg.AdminToken = "admin-secret"
	env := newTestEnv(t, cfg)
	access1, refresh1, _ := registerTokenPair(t, env, "alice")
	access2, refresh2 := loginTokenPair(t, env, "alice")
	var sessionID string
	if err := env.authPool.QueryRow(env.ctx,
		`SELECT id FROM session_tokens WHERE token_hash=$1`, sha256Sum(refresh1)).Scan(&sessionID); err != nil {
		t.Fatalf("query session token id: %v", err)
	}

	rec := env.request(t, http.MethodPost, "/v1/admin/auth/revoke", map[string]any{"session_id": sessionID}, cfg.AdminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("session revoke status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := env.request(t, http.MethodGet, "/v1/me", nil, access1, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked family access status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := env.request(t, http.MethodPost, "/v1/auth/refresh", map[string]any{"refresh_token": refresh1}, "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked family refresh status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := env.request(t, http.MethodGet, "/v1/me", nil, access2, nil); rec.Code != http.StatusOK {
		t.Fatalf("other family access status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := env.request(t, http.MethodPost, "/v1/auth/refresh", map[string]any{"refresh_token": refresh2}, "", nil); rec.Code != http.StatusOK {
		t.Fatalf("other family refresh status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAdminRevokeRejectsAmbiguousSelector(t *testing.T) {
	cfg := testConfig()
	cfg.AdminToken = "admin-secret"
	env := newTestEnv(t, cfg)
	for _, body := range []map[string]any{{}, {"user_id": "u1", "session_id": "s1"}} {
		rec := env.request(t, http.MethodPost, "/v1/admin/auth/revoke", body, cfg.AdminToken, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("ambiguous selector status = %d body=%s", rec.Code, rec.Body.String())
		}
	}
}

func TestLoginAndRefreshUseStrictRateLimit(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
		body map[string]any
	}{
		{"login", "/v1/auth/login", map[string]any{"username": "missing", "password": "wrong"}},
		{"refresh", "/v1/auth/refresh", map[string]any{"refresh_token": "unknown"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.AuthRateLimit = api.RateLimit{RatePerSecond: 0.001, Burst: 2}
			env := newTestEnv(t, cfg)
			for i := 1; i <= 2; i++ {
				if rec := env.request(t, http.MethodPost, tc.path, tc.body, "", nil); rec.Code != http.StatusUnauthorized {
					t.Fatalf("request %d status = %d body=%s", i, rec.Code, rec.Body.String())
				}
			}
			rec := env.request(t, http.MethodPost, tc.path, tc.body, "", nil)
			if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
				t.Fatalf("limited request = %d body=%s", rec.Code, rec.Body.String())
			}
		})
	}
}

func sha256Sum(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
