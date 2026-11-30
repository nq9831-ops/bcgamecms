package main

import (
	"bcgame/internal/admin"
	"bcgame/internal/config"
	"bcgame/internal/httplog"
	"bcgame/internal/ledger"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const defaultDatabaseURL = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"

// newServer wires the ledger HTTP surface onto the given store.
func newServer(cfg config.Config, store *ledger.Store, adminToken string) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		if store == nil || store.Ping(r.Context()) != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	adminOnly := func(next http.HandlerFunc) http.Handler {
		return admin.Authenticate(adminToken, "ledger-admin", next)
	}
	mux.Handle("POST /accounts", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			TenantID string `json:"tenant_id"`
			UserID   string `json:"user_id"`
			Currency string `json:"currency"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, `{"error":"invalid json"}`, http.StatusBadRequest)
			return
		}
		id, err := store.CreateAccount(r.Context(), body.TenantID, body.UserID, body.Currency)
		if err != nil {
			http.Error(w, `{"error":"create account failed"}`, http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]int64{"account_id": id})
	}))
	mux.Handle("GET /accounts/{id}/balance", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			http.Error(w, `{"error":"invalid account id"}`, http.StatusBadRequest)
			return
		}
		available, frozen, pending, bonusLocked, err := store.GetBalance(r.Context(), id)
		if err != nil {
			http.Error(w, `{"error":"balance not found"}`, http.StatusNotFound)
			return
		}
		writeJSON(w, http.StatusOK, map[string]int64{
			"available":    available,
			"frozen":       frozen,
			"pending":      pending,
			"bonus_locked": bonusLocked,
		})
	}))
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	return &http.Server{
		Addr: cfg.ListenAddress, Handler: httplog.Middleware(logger, mux),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second,
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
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
	adminToken := strings.TrimSpace(os.Getenv("ADMIN_TOKEN"))
	if adminToken == "" {
		log.Fatal("ledger: ADMIN_TOKEN is required")
	}

	dsn := os.Getenv("LEDGER_DATABASE_URL")
	if dsn == "" {
		dsn = defaultDatabaseURL
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		log.Fatalf("ledger: connect database: %v", err)
	}
	defer pool.Close()
	pingCtx, cancelPing := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelPing()
	if err := pool.Ping(pingCtx); err != nil {
		log.Fatalf("ledger: ping database: %v", err)
	}
	store := ledger.NewStore(pool)

	provider := config.NewProvider(cfg)
	watchCtx, stopWatch := context.WithCancel(context.Background())
	defer stopWatch()
	go func() {
		if err := provider.Watch(watchCtx, path, 5*time.Second); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("ledger: config watch stopped: %v", err)
		}
	}()

	srv := newServer(cfg, store, adminToken)
	stopSignals, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	serveErrors := make(chan error, 1)
	go func() { serveErrors <- srv.ListenAndServe() }()
	log.Printf("ledger: listening on %s", cfg.ListenAddress)
	select {
	case err := <-serveErrors:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("ledger: serve: %v", err)
		}
	case <-stopSignals.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Fatalf("ledger: shutdown: %v", err)
		}
	}
}
