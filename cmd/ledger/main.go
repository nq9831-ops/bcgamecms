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

// newServer 只暴露 /healthz 健康检查；账本写入接口在业务契约确认前不对外暴露。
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
		log.Fatalf("ledger: read config: %v", err)
	}
	cfg, err := config.Load(bytes.NewReader(data))
	if err != nil {
		log.Fatalf("ledger: invalid config: %v", err)
	}

	provider := config.NewProvider(cfg)
	watchCtx, stopWatch := context.WithCancel(context.Background())
	defer stopWatch()
	go func() {
		if err := provider.Watch(watchCtx, path, 5*time.Second); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("ledger: config watch stopped: %v", err)
		}
	}()

	log.Printf("ledger: listening on %s", cfg.ListenAddress)
	if err := newServer(cfg).ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}
