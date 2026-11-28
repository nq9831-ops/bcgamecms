// Command auth exposes registration and login over HTTP. It shares the
// config and structured-logging conventions of gateway/ledger, and connects
// to the auth schema of the shared local PostgreSQL.
package main

import (
	"bcgame/internal/auth"
	"bcgame/internal/config"
	"bcgame/internal/httplog"
	"context"
	"encoding/json"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"
)

const defaultAuthDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=auth"

type handler struct {
	svc *auth.Service
}

func newHandler(svc *auth.Service) http.Handler {
	h := &handler{svc: svc}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /register", h.register)
	mux.HandleFunc("POST /login", h.login)
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	return httplog.Middleware(logger, mux)
}

type credentials struct {
	TenantID string `json:"tenant_id"`
	Username string `json:"username"`
	Password string `json:"password"`
}

func (h *handler) register(w http.ResponseWriter, r *http.Request) {
	var c credentials
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if c.TenantID == "" {
		c.TenantID = "t1"
	}
	id, err := h.svc.Register(r.Context(), c.TenantID, c.Username, c.Password)
	if err != nil {
		if errors.Is(err, auth.ErrUsernameTaken) {
			http.Error(w, "username taken", http.StatusConflict)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"user_id": id})
}

func (h *handler) login(w http.ResponseWriter, r *http.Request) {
	var c credentials
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if c.TenantID == "" {
		c.TenantID = "t1"
	}
	access, refresh, err := h.svc.Login(r.Context(), c.TenantID, c.Username, c.Password)
	if err != nil {
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"access_token": access, "refresh_token": refresh})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func main() {
	cfg, err := config.LoadString(os.Getenv("SERVICE_CONFIG"))
	if err != nil {
		log.Fatalf("auth: invalid config: %v", err)
	}
	dsn := os.Getenv("AUTH_DATABASE_URL")
	if dsn == "" {
		dsn = defaultAuthDSN
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		log.Fatalf("auth: connect: %v", err)
	}
	defer pool.Close()
	svc := auth.NewService(auth.NewStore(pool))
	srv := &http.Server{Addr: cfg.ListenAddress, Handler: newHandler(svc)}
	log.Printf("auth: listening on %s", cfg.ListenAddress)
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}
