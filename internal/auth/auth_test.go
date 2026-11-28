package auth

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

const defaultAuthDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=auth"

func setupAuth(t *testing.T) *Service {
	t.Helper()
	dsn := os.Getenv("TEST_AUTH_DATABASE_URL")
	if dsn == "" {
		dsn = defaultAuthDSN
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
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS auth CASCADE"); err != nil {
		pool.Close()
		t.Fatalf("drop schema: %v", err)
	}
	if _, err := pool.Exec(ctx, "CREATE SCHEMA auth"); err != nil {
		pool.Close()
		t.Fatalf("create schema: %v", err)
	}
	for _, name := range []string{"001_init.sql", "002_kyc.sql"} {
		migration, err := os.ReadFile("../../db/auth/migrations/" + name)
		if err != nil {
			pool.Close()
			t.Fatalf("read migration %s: %v", name, err)
		}
		if _, err := pool.Exec(ctx, string(migration)); err != nil {
			pool.Close()
			t.Fatalf("apply migration %s: %v", name, err)
		}
	}
	t.Cleanup(pool.Close)
	return NewService(NewStore(pool))
}

func TestRegisterAndLogin(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()

	if _, err := s.Register(ctx, "t1", "alice", "Str0ng!Passw0rd"); err != nil {
		t.Fatalf("register: %v", err)
	}
	access, refresh, err := s.Login(ctx, "t1", "alice", "Str0ng!Passw0rd")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if access == "" || refresh == "" {
		t.Fatal("login must return non-empty access and refresh tokens")
	}
}

func TestRegisterDuplicateUsername(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()

	if _, err := s.Register(ctx, "t1", "alice", "Str0ng!Passw0rd"); err != nil {
		t.Fatalf("register: %v", err)
	}
	// 大小写变体判重
	if _, err := s.Register(ctx, "t1", "Alice", "Str0ng!Passw0rd"); !errors.Is(err, ErrUsernameTaken) {
		t.Fatalf("expected ErrUsernameTaken, got %v", err)
	}
}

func TestLoginWrongPassword(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()

	if _, err := s.Register(ctx, "t1", "alice", "Str0ng!Passw0rd"); err != nil {
		t.Fatalf("register: %v", err)
	}
	if _, _, err := s.Login(ctx, "t1", "alice", "wrong-password"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials, got %v", err)
	}
}

func TestLoginUnknownUser(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()

	// 账号不存在与密码错返回同一错误（防枚举）
	if _, _, err := s.Login(ctx, "t1", "nobody", "whatever-password"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials for unknown user, got %v", err)
	}
}

func TestLoginLockoutAfterFiveFailures(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()

	if _, err := s.Register(ctx, "t1", "alice", "Str0ng!Passw0rd"); err != nil {
		t.Fatalf("register: %v", err)
	}
	for i := 0; i < 5; i++ {
		if _, _, err := s.Login(ctx, "t1", "alice", "wrong-password"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("failure %d: expected ErrInvalidCredentials, got %v", i+1, err)
		}
	}
	// 第 6 次即使密码正确也应被锁
	if _, _, err := s.Login(ctx, "t1", "alice", "Str0ng!Passw0rd"); !errors.Is(err, ErrAccountLocked) {
		t.Fatalf("expected ErrAccountLocked after 5 failures, got %v", err)
	}
}
