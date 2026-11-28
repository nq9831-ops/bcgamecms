package config

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mustConfig(t *testing.T, addr string) Config {
	t.Helper()
	cfg, err := LoadString(`{"version":1,"listenAddress":"` + addr + `"}`)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestProviderGetInitial(t *testing.T) {
	p := NewProvider(mustConfig(t, "127.0.0.1:8080"))
	if got := p.Get(); got.ListenAddress != "127.0.0.1:8080" {
		t.Fatalf("initial address = %q, want 127.0.0.1:8080", got.ListenAddress)
	}
}

func TestProviderReloadValid(t *testing.T) {
	p := NewProvider(mustConfig(t, "127.0.0.1:8080"))
	if err := p.Reload(strings.NewReader(`{"version":1,"listenAddress":"127.0.0.1:8081"}`)); err != nil {
		t.Fatalf("valid reload: %v", err)
	}
	if got := p.Get(); got.ListenAddress != "127.0.0.1:8081" {
		t.Fatalf("after valid reload = %q, want 127.0.0.1:8081", got.ListenAddress)
	}
}

func TestProviderReloadInvalidKeepsOld(t *testing.T) {
	p := NewProvider(mustConfig(t, "127.0.0.1:8080"))
	if err := p.Reload(strings.NewReader(`{"version":0,"listenAddress":"127.0.0.1:8081"}`)); err == nil {
		t.Fatal("expected invalid reload to fail")
	}
	if got := p.Get(); got.ListenAddress != "127.0.0.1:8080" {
		t.Fatalf("invalid reload must keep old config, got %q", got.ListenAddress)
	}
}

func TestProviderWatchAppliesValidAndKeepsOldOnInvalid(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"version":1,"listenAddress":"127.0.0.1:8080"}`)

	p := NewProvider(mustConfig(t, "127.0.0.1:8080"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- p.Watch(ctx, path, 5*time.Millisecond) }()

	// 非法配置：校验失败，保留旧版。
	write(`{"version":0,"listenAddress":"127.0.0.1:9999"}`)
	time.Sleep(30 * time.Millisecond)
	if got := p.Get(); got.ListenAddress != "127.0.0.1:8080" {
		t.Fatalf("invalid watch must keep old, got %q", got.ListenAddress)
	}

	// 合法配置：原子切换到新版。
	write(`{"version":1,"listenAddress":"127.0.0.1:8082"}`)
	deadline := time.Now().Add(time.Second)
	for p.Get().ListenAddress != "127.0.0.1:8082" && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := p.Get(); got.ListenAddress != "127.0.0.1:8082" {
		t.Fatalf("valid watch must apply new config, got %q", got.ListenAddress)
	}

	cancel()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatalf("watch returned %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("watch did not stop on cancel")
	}
}
