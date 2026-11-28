package config

import (
	"context"
	"io"
	"os"
	"sync/atomic"
	"time"
)

// Provider holds the current validated Config and swaps it atomically on a
// successful reload. A failed reload (parse/validation error or a missing
// file) returns an error and leaves the previous config in place, per
// 06_配置中心与零硬编码规范.md §5.2: "校验失败保留旧配置，绝不切换到半成品".
type Provider struct {
	cur atomic.Pointer[Config]
}

func NewProvider(cfg Config) *Provider {
	p := &Provider{}
	p.cur.Store(&cfg)
	return p
}

// Get returns the current config snapshot. It is safe for concurrent use.
func (p *Provider) Get() Config {
	return *p.cur.Load()
}

// Reload parses and validates input, then atomically swaps it in on success.
func (p *Provider) Reload(input io.Reader) error {
	cfg, err := Load(input)
	if err != nil {
		return err
	}
	p.cur.Store(&cfg)
	return nil
}

// Watch polls path at the given interval and reloads on change. Parse and
// validation failures, as well as a missing file, keep the previous config
// and continue polling. It returns ctx.Err() when the context is cancelled.
func (p *Provider) Watch(ctx context.Context, path string, interval time.Duration) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			f, err := os.Open(path)
			if err != nil {
				continue
			}
			err = p.Reload(f)
			_ = f.Close()
			if err != nil {
				continue
			}
		}
	}
}
