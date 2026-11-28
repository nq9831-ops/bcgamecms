// Command auth exposes registration and login over HTTP. It shares the
// config and structured-logging conventions of gateway/ledger, and connects
// to the auth schema of the shared local PostgreSQL.
package main

import (
	"bcgame/internal/auth"
	"bcgame/internal/config"
	"bcgame/internal/httplog"
	"bcgame/internal/ledger"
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
const defaultLedgerDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
const defaultCurrency = "CNY"

type handler struct {
	svc         *auth.Service
	ledgerStore *ledger.Store
}

func newHandler(svc *auth.Service, ledgerStore *ledger.Store) http.Handler {
	h := &handler{svc: svc, ledgerStore: ledgerStore}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /register", h.register)
	mux.HandleFunc("POST /login", h.login)
	mux.HandleFunc("POST /kyc", h.submitKYC)
	mux.HandleFunc("GET /kyc/{user_id}", h.kycStatus)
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
	// Lazy primary-wallet creation: best-effort. A failure here must not
	// block registration (the wallet can be reconciled later).
	if _, err := h.ledgerStore.CreateAccount(r.Context(), c.TenantID, id, defaultCurrency); err != nil {
		slog.Error("auth: create primary wallet", "tenant_id", c.TenantID, "user_id", id, "err", err)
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

type kycRequest struct {
	TenantID string `json:"tenant_id"`
	UserID   string `json:"user_id"`
	Level    int16  `json:"level"`
	DocType  string `json:"doc_type"`
	DocNo    string `json:"doc_no"`
	Name     string `json:"name"`
}

func (h *handler) submitKYC(w http.ResponseWriter, r *http.Request) {
	var c kycRequest
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if c.TenantID == "" {
		c.TenantID = "t1"
	}
	if c.UserID == "" || c.DocNo == "" || c.Name == "" {
		http.Error(w, "user_id, doc_no and name are required", http.StatusBadRequest)
		return
	}
	if c.Level == 0 {
		c.Level = 1
	}
	if c.Level < 1 || c.Level > 3 {
		http.Error(w, "level must be 1..3", http.StatusBadRequest)
		return
	}
	if c.DocType == "" {
		c.DocType = "ID_CARD"
	}
	recordID, err := h.svc.SubmitKYC(r.Context(), c.TenantID, c.UserID, c.Level, c.DocType, c.DocNo, c.Name)
	if err != nil {
		http.Error(w, "submit failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"record_id": recordID})
}

func (h *handler) kycStatus(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("user_id")
	status, err := h.svc.GetKYCStatus(r.Context(), userID)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int16{"status": status})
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

	ledgerDSN := os.Getenv("LEDGER_DATABASE_URL")
	if ledgerDSN == "" {
		ledgerDSN = defaultLedgerDSN
	}
	ledgerPool, err := pgxpool.New(context.Background(), ledgerDSN)
	if err != nil {
		log.Fatalf("auth: connect ledger: %v", err)
	}
	defer ledgerPool.Close()

	svc := auth.NewService(auth.NewStore(pool))
	ledgerStore := ledger.NewStore(ledgerPool)
	srv := &http.Server{Addr: cfg.ListenAddress, Handler: newHandler(svc, ledgerStore)}
	log.Printf("auth: listening on %s", cfg.ListenAddress)
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}
