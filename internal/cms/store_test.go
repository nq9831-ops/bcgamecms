package cms

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// newPoolForConfig 返回一个不实际连接的池，仅用于 NewStore 的配置校验单测。
func newPoolForConfig(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(),
		"postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestDefaultConfigGrayPercentIs100(t *testing.T) {
	if got := DefaultConfig().GrayPercent; got != 100 {
		t.Fatalf("DefaultConfig().GrayPercent = %d, want 100", got)
	}
}

func TestNewStorePreservesExplicitZeroGrayPercent(t *testing.T) {
	pool := newPoolForConfig(t)
	cfg := DefaultConfig()
	cfg.Schema = "w0_cms"
	cfg.GrayPercent = 0
	s, err := NewStore(pool, cfg)
	if err != nil {
		t.Fatalf("NewStore with explicit GrayPercent 0: %v", err)
	}
	if s.cfg.GrayPercent != 0 {
		t.Fatalf("GrayPercent = %d, want 0 (explicit 0%% gray must not become 100)", s.cfg.GrayPercent)
	}
}

func TestNewStoreBoundsGrayPercent(t *testing.T) {
	pool := newPoolForConfig(t)
	for _, bad := range []int{-1, 101} {
		cfg := DefaultConfig()
		cfg.Schema = "w0_cms"
		cfg.GrayPercent = bad
		if _, err := NewStore(pool, cfg); err == nil {
			t.Fatalf("NewStore with GrayPercent %d: expected error, got nil", bad)
		}
	}
	for _, ok := range []int{0, 50, 100} {
		cfg := DefaultConfig()
		cfg.Schema = "w0_cms"
		cfg.GrayPercent = ok
		s, err := NewStore(pool, cfg)
		if err != nil {
			t.Fatalf("NewStore with GrayPercent %d: unexpected error %v", ok, err)
		}
		if s.cfg.GrayPercent != ok {
			t.Fatalf("GrayPercent = %d, want %d", s.cfg.GrayPercent, ok)
		}
	}
}
