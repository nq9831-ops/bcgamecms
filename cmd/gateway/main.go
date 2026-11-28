package main

import (
	"bcgame/internal/config"
	"bytes"
	"log"
	"net/http"
	"os"
)

// newServer 只暴露 /healthz 健康检查，不向公网暴露任何交易入口。
func newServer(cfg config.Config) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	return &http.Server{Addr: cfg.ListenAddress, Handler: mux}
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
	log.Printf("gateway: listening on %s", cfg.ListenAddress)
	if err := newServer(cfg).ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}
