package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"bcgame/internal/api"
)

func TestRegistrationIdempotencyReplaysTokenPairAndRejectsChangedPayload(t *testing.T) {
	env := newTestEnv(t, testConfig())
	body := map[string]any{"username": "register_idem", "password": "Str0ng!Passw0rd"}
	headers := map[string]string{"Idempotency-Key": "register-idem-1"}

	first := env.request(t, http.MethodPost, "/v1/auth/register", body, "", headers)
	if first.Code != http.StatusCreated {
		t.Fatalf("first register status = %d body=%s", first.Code, first.Body.String())
	}
	original := decodeData(t, first)
	for _, key := range []string{"user_id", "access_token", "refresh_token", "token_type", "expires_in"} {
		if original[key] == nil || original[key] == "" {
			t.Fatalf("registration response missing %q: %#v", key, original)
		}
	}
	if original["token_type"] != "Bearer" || original["access_token"] == original["refresh_token"] {
		t.Fatalf("registration did not return a bearer token pair: %#v", original)
	}

	replay := env.request(t, http.MethodPost, "/v1/auth/register", body, "", headers)
	if replay.Code != http.StatusCreated {
		t.Fatalf("replay status = %d body=%s", replay.Code, replay.Body.String())
	}
	replayed := decodeData(t, replay)
	for _, key := range []string{"user_id", "access_token", "refresh_token", "token_type", "expires_in"} {
		if replayed[key] != original[key] {
			t.Fatalf("replay %s = %#v, want original %#v", key, replayed[key], original[key])
		}
	}

	body["password"] = "An0ther!Passw0rd"
	conflict := env.request(t, http.MethodPost, "/v1/auth/register", body, "", headers)
	if conflict.Code != http.StatusConflict {
		t.Fatalf("changed payload status = %d body=%s", conflict.Code, conflict.Body.String())
	}
	if code, _, _ := decodeError(t, conflict); code != api.CodeConflict {
		t.Fatalf("changed payload code = %q, want %q", code, api.CodeConflict)
	}

	var users int
	if err := env.authPool.QueryRow(env.ctx, `SELECT count(*) FROM users WHERE username='register_idem'`).Scan(&users); err != nil {
		t.Fatal(err)
	}
	if users != 1 {
		t.Fatalf("registration created %d users, want 1", users)
	}
	var tokens int
	if err := env.authPool.QueryRow(env.ctx, `SELECT count(*) FROM session_tokens WHERE user_id=$1`, original["user_id"]).Scan(&tokens); err != nil {
		t.Fatal(err)
	}
	if tokens != 2 {
		t.Fatalf("registration issued %d session token rows, want one access/refresh pair", tokens)
	}
}

func TestRegistrationReplaySurvivesServerMemoryLoss(t *testing.T) {
	env := newTestEnv(t, testConfig())
	body := map[string]any{"username": "register_persistent", "password": "Str0ng!Passw0rd"}
	headers := map[string]string{"Idempotency-Key": "persistent-registration-key"}
	first := env.request(t, http.MethodPost, "/v1/auth/register", body, "", headers)
	if first.Code != http.StatusCreated {
		t.Fatalf("first registration = %d %s", first.Code, first.Body.String())
	}
	firstData := decodeData(t, first)

	env.server.registrationMu.Lock()
	env.server.registrations = make(map[string]*registrationClaim)
	env.server.registrationMu.Unlock()

	second := env.request(t, http.MethodPost, "/v1/auth/register", body, "", headers)
	if second.Code != http.StatusCreated {
		t.Fatalf("persistent replay = %d %s", second.Code, second.Body.String())
	}
	secondData := decodeData(t, second)
	if secondData["user_id"] != firstData["user_id"] || secondData["access_token"] == "" || secondData["refresh_token"] == "" {
		t.Fatalf("persistent replay mismatch: first=%#v second=%#v", firstData, secondData)
	}
	var users int
	if err := env.authPool.QueryRow(env.ctx, `SELECT count(*) FROM users WHERE username='register_persistent'`).Scan(&users); err != nil {
		t.Fatal(err)
	}
	if users != 1 {
		t.Fatalf("persistent replay created %d users, want 1", users)
	}
}

func TestRegistrationClaimRecoversAfterUserCreationBeforeSession(t *testing.T) {
	env := newTestEnv(t, testConfig())
	payload := credentials{TenantID: "t1", Username: "register_recover", Password: "Str0ng!Passw0rd"}
	requestHash, err := registrationRequestHash("t1", payload)
	if err != nil {
		t.Fatal(err)
	}
	owner, _, err := env.server.authStore.ClaimRegistration(env.ctx, "t1", "recover-key", requestHash)
	if err != nil || !owner {
		t.Fatalf("claim owner=%v err=%v", owner, err)
	}
	userID, err := env.server.auth.RegisterWithIdempotency(env.ctx, "t1", payload.Username, payload.Password, "recover-key")
	if err != nil {
		t.Fatalf("atomic registration: %v", err)
	}
	owner, record, err := env.server.authStore.ClaimRegistration(env.ctx, "t1", "recover-key", requestHash)
	if err != nil || owner || record.UserID != userID {
		t.Fatalf("recovery claim owner=%v record=%+v err=%v", owner, record, err)
	}
	if err := env.server.authStore.CompleteRegistration(env.ctx, "t1", "recover-key", userID); err != nil {
		t.Fatalf("complete recovered registration: %v", err)
	}
}

func TestExpiredRegistrationClaimWithUserIsRecoveredNotDeleted(t *testing.T) {
	env := newTestEnv(t, testConfig())
	payload := credentials{TenantID: "t1", Username: "expired_recover", Password: "Str0ng!Passw0rd"}
	requestHash, err := registrationRequestHash("t1", payload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.authPool.Exec(env.ctx, `
		INSERT INTO registration_idempotency
			(tenant_id,idempotency_key,request_hash,user_id,status,expires_at)
		VALUES ('t1','expired-key',$1,'recovered-user',1,now()-interval '1 hour')`, requestHash); err != nil {
		t.Fatal(err)
	}
	owner, record, err := env.server.authStore.ClaimRegistration(env.ctx, "t1", "expired-key", requestHash)
	if err != nil || owner || record.UserID != "recovered-user" {
		t.Fatalf("expired recovered claim owner=%v record=%+v err=%v", owner, record, err)
	}
}

func TestRegistrationWithoutIdempotencyKeyRemainsSupported(t *testing.T) {
	env := newTestEnv(t, testConfig())
	rec := env.request(t, http.MethodPost, "/v1/auth/register", map[string]any{
		"username": "register_without_key", "password": "Str0ng!Passw0rd",
	}, "", nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("registration without key status = %d body=%s", rec.Code, rec.Body.String())
	}
	data := decodeData(t, rec)
	if data["access_token"] == "" || data["refresh_token"] == "" || data["user_id"] == "" {
		t.Fatalf("registration without key did not issue a session: %#v", data)
	}
}

func TestRegistrationConcurrentReplayCreatesOneUserAndOneTokenPair(t *testing.T) {
	env := newTestEnv(t, testConfig())
	payload, err := json.Marshal(map[string]any{
		"tenant_id": "t1", "username": "register_concurrent", "password": "Str0ng!Passw0rd",
	})
	if err != nil {
		t.Fatal(err)
	}
	type response struct {
		code int
		body []byte
	}
	const attempts = 8
	responses := make(chan response, attempts)
	var wg sync.WaitGroup
	for range attempts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/v1/auth/register", bytes.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", "register-concurrent-key")
			rec := httptest.NewRecorder()
			env.server.Handler().ServeHTTP(rec, req)
			responses <- response{code: rec.Code, body: append([]byte(nil), rec.Body.Bytes()...)}
		}()
	}
	wg.Wait()
	close(responses)

	var original map[string]any
	for got := range responses {
		if got.code != http.StatusCreated {
			t.Fatalf("concurrent register status = %d body=%s", got.code, got.body)
		}
		rec := httptest.NewRecorder()
		rec.Code = got.code
		rec.Body.Write(got.body)
		data := decodeData(t, rec)
		if original == nil {
			original = data
		} else if !reflect.DeepEqual(data, original) {
			t.Fatalf("concurrent replay = %#v, want %#v", data, original)
		}
	}
	if original == nil {
		t.Fatal("no registration responses")
	}
	var users, tokens int
	if err := env.authPool.QueryRow(env.ctx, `SELECT count(*) FROM users WHERE username='register_concurrent'`).Scan(&users); err != nil {
		t.Fatal(err)
	}
	if err := env.authPool.QueryRow(env.ctx, `SELECT count(*) FROM session_tokens WHERE user_id=$1`, original["user_id"]).Scan(&tokens); err != nil {
		t.Fatal(err)
	}
	if users != 1 || tokens != 2 {
		t.Fatalf("concurrent registration created users=%d tokens=%d, want 1/2", users, tokens)
	}
}
