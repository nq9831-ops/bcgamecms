package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"bcgame/internal/auth"

	"github.com/jackc/pgx/v5/pgxpool"
)

const testAuthDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=auth_cmd"

func setupHandler(t *testing.T) http.Handler {
	t.Helper()
	dsn := os.Getenv("TEST_AUTH_DATABASE_URL")
	if dsn == "" {
		dsn = testAuthDSN
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	ctx := context.Background()
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Skipf("postgres unreachable: %v", err)
	}
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS auth_cmd CASCADE"); err != nil {
		pool.Close()
		t.Fatalf("drop schema: %v", err)
	}
	if _, err := pool.Exec(ctx, "CREATE SCHEMA auth_cmd"); err != nil {
		pool.Close()
		t.Fatalf("create schema: %v", err)
	}
	migration, err := os.ReadFile("../../db/auth/migrations/001_init.sql")
	if err != nil {
		pool.Close()
		t.Fatalf("read migration: %v", err)
	}
	if _, err := pool.Exec(ctx, string(migration)); err != nil {
		pool.Close()
		t.Fatalf("apply migration: %v", err)
	}
	t.Cleanup(pool.Close)
	return newHandler(auth.NewService(auth.NewStore(pool)))
}

func postJSON(t *testing.T, h http.Handler, path string, body map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRegisterEndpoint(t *testing.T) {
	h := setupHandler(t)
	rec := postJSON(t, h, "/register", map[string]string{"username": "alice", "password": "Str0ng!Passw0rd"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("register status = %d, want 201; body=%s", rec.Code, rec.Body.String())
	}
}

func TestRegisterDuplicateEndpoint(t *testing.T) {
	h := setupHandler(t)
	postJSON(t, h, "/register", map[string]string{"username": "alice", "password": "Str0ng!Passw0rd"})
	rec := postJSON(t, h, "/register", map[string]string{"username": "Alice", "password": "Str0ng!Passw0rd"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate register status = %d, want 409", rec.Code)
	}
}

func TestLoginEndpoint(t *testing.T) {
	h := setupHandler(t)
	postJSON(t, h, "/register", map[string]string{"username": "alice", "password": "Str0ng!Passw0rd"})

	rec := postJSON(t, h, "/login", map[string]string{"username": "alice", "password": "Str0ng!Passw0rd"})
	if rec.Code != http.StatusOK {
		t.Fatalf("login status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode login response: %v", err)
	}
	if resp["access_token"] == "" || resp["refresh_token"] == "" {
		t.Fatal("login must return access_token and refresh_token")
	}
}

func TestLoginWrongPasswordEndpoint(t *testing.T) {
	h := setupHandler(t)
	postJSON(t, h, "/register", map[string]string{"username": "alice", "password": "Str0ng!Passw0rd"})

	rec := postJSON(t, h, "/login", map[string]string{"username": "alice", "password": "wrong-password"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong-password login status = %d, want 401", rec.Code)
	}
}
