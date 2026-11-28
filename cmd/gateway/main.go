package main

import (
	"bcgame/internal/config"
	"bcgame/internal/httplog"
	"bytes"
	"context"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"os"
	"time"
)

// newServer 只暴露 /healthz 健康检查，不向公网暴露任何交易入口。
func newServer(cfg config.Config) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	return &http.Server{Addr: cfg.ListenAddress, Handler: httplog.Middleware(logger, mux)}
}

func main() {
	path := os.Getenv("CONFIG_FILE")
	if path == "" {
		path = "config.json"
	}
	data, err := os.ReadFile(path)
	if err != nil {
		log.Fatalf("gateway: read config: %v", err)
	}
	cfg, err := config.Load(bytes.NewReader(data))
	if err != nil {
		log.Fatalf("gateway: invalid config: %v", err)
	}

	provider := config.NewProvider(cfg)
	watchCtx, stopWatch := context.WithCancel(context.Background())
	defer stopWatch()
	go func() {
		if err := provider.Watch(watchCtx, path, 5*time.Second); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("gateway: config watch stopped: %v", err)
		}
	}()

	log.Printf("gateway: listening on %s", cfg.ListenAddress)
	if err := newServer(cfg).ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}
