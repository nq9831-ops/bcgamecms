// Command auth exposes registration and login over HTTP. It shares the
// config and structured-logging conventions of gateway/ledger, and connects
// to the auth schema of the shared local PostgreSQL.
package main

import (
	"bcgame/internal/admin"
	"bcgame/internal/api"
	"bcgame/internal/auth"
	"bcgame/internal/config"
	"bcgame/internal/httplog"
	"bcgame/internal/ledger"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

const defaultAuthDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=auth"
const defaultLedgerDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
const defaultCurrency = "CNY"
const defaultKYCPendingTTL = 72 * time.Hour
const defaultKYCFileStoreTimeout = 10 * time.Second
const defaultKYCFileStoreMaxBytes int64 = 5 << 20
const maxKYCRequestBodyBytes = 64 << 10

type handler struct {
	svc         *auth.Service
	ledgerStore *ledger.Store
}

type authIdentityContextKey struct{}

type authIdentity struct {
	tenantID string
	userID   string
}

func (h *handler) requireUser(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(r.Header.Get("Authorization"), " ")
		if len(parts) != 2 || parts[0] != "Bearer" || parts[1] == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		tenantID, userID, err := h.svc.Authenticate(r.Context(), parts[1])
		if err != nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		*r = *r.WithContext(context.WithValue(r.Context(), authIdentityContextKey{}, authIdentity{tenantID: tenantID, userID: userID}))
		next.ServeHTTP(w, r)
	})
}

func newHandler(svc *auth.Service, ledgerStore *ledger.Store, adminToken string) http.Handler {
	h := &handler{svc: svc, ledgerStore: ledgerStore}
	adminOnly := func(next http.HandlerFunc) http.Handler {
		return admin.Authenticate(strings.TrimSpace(adminToken), "auth-scheduler", next)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /register", h.register)
	mux.HandleFunc("POST /login", h.login)
	mux.HandleFunc("POST /kyc", h.requireUser(h.submitKYC).ServeHTTP)
	mux.Handle("GET /kyc/{user_id}", h.requireUser(h.kycStatus))
	mux.Handle("POST /internal/kyc/expire", adminOnly(h.expireKYC))
	mux.Handle("POST /internal/kyc/gc", adminOnly(h.gcKYCFiles))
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
	r.Body = http.MaxBytesReader(w, r.Body, maxKYCRequestBodyBytes)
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
	r.Body = http.MaxBytesReader(w, r.Body, maxKYCRequestBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if c.TenantID == "" {
		c.TenantID = "t1"
	}
	access, refresh, err := h.svc.LoginWithSession(r.Context(), c.TenantID, c.Username, c.Password)
	if err != nil {
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"access_token": access, "refresh_token": refresh})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	_ = api.WriteJSON(w, status, v)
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
	identity, _ := r.Context().Value(authIdentityContextKey{}).(authIdentity)
	var c kycRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxKYCRequestBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	c.TenantID = identity.tenantID
	c.UserID = identity.userID
	if c.DocNo == "" || c.Name == "" {
		http.Error(w, "doc_no and name are required", http.StatusBadRequest)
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
		if errors.Is(err, auth.ErrKYCIndexKeyMissing) {
			http.Error(w, "kyc identity index is not configured", http.StatusServiceUnavailable)
			return
		}
		if errors.Is(err, auth.ErrKYCDuplicateApproved) {
			http.Error(w, "kyc document is already verified", http.StatusConflict)
			return
		}
		http.Error(w, "submit failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"record_id": recordID})
}

func (h *handler) kycStatus(w http.ResponseWriter, r *http.Request) {
	identity, _ := r.Context().Value(authIdentityContextKey{}).(authIdentity)
	userID := r.PathValue("user_id")
	if userID != identity.userID {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	status, err := h.svc.GetKYCStatus(r.Context(), userID)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int16{"status": status})
}

type kycMaintenanceRequest struct {
	Now       time.Time `json:"now"`
	OlderThan time.Time `json:"older_than"`
	Limit     int       `json:"limit"`
}

func decodeKYCMaintenanceRequest(w http.ResponseWriter, r *http.Request, target any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxKYCRequestBodyBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return fmt.Errorf("trailing request data")
	}
	return nil
}

func (h *handler) expireKYC(w http.ResponseWriter, r *http.Request) {
	var request kycMaintenanceRequest
	if err := decodeKYCMaintenanceRequest(w, r, &request); err != nil || request.Limit < 0 || !request.OlderThan.IsZero() {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	count, err := h.svc.ExpireKYC(r.Context(), request.Now, request.Limit)
	if err != nil {
		http.Error(w, "expire failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"expired": count})
}

func (h *handler) gcKYCFiles(w http.ResponseWriter, r *http.Request) {
	var request kycMaintenanceRequest
	if err := decodeKYCMaintenanceRequest(w, r, &request); err != nil || request.Limit < 0 || !request.Now.IsZero() {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	count, err := h.svc.DeleteOrphanKYCFiles(r.Context(), request.OlderThan, request.Limit)
	if err != nil {
		if errors.Is(err, auth.ErrKYCFileListUnsupported) {
			http.Error(w, "file listing unsupported", http.StatusNotImplemented)
			return
		}
		if errors.Is(err, auth.ErrKYCFileNotConfigured) {
			http.Error(w, "file storage not configured", http.StatusServiceUnavailable)
			return
		}
		http.Error(w, "gc failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"deleted": count})
}

func parseKYCPendingTTL(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return defaultKYCPendingTTL, nil
	}
	ttl, err := time.ParseDuration(raw)
	if err != nil || ttl <= 0 {
		return 0, fmt.Errorf("auth: KYC_PENDING_TTL must be a positive duration")
	}
	return ttl, nil
}

func newAuthStore(pool *pgxpool.Pool, getenv func(string) string) (*auth.Store, error) {
	ttl, err := parseKYCPendingTTL(getenv("KYC_PENDING_TTL"))
	if err != nil {
		return nil, err
	}
	filesDir := strings.TrimSpace(getenv("KYC_FILES_DIR"))
	baseURL := strings.TrimSpace(getenv("KYC_FILE_STORE_URL"))
	if filesDir != "" && baseURL != "" {
		return nil, fmt.Errorf("auth: KYC_FILES_DIR and KYC_FILE_STORE_URL are mutually exclusive")
	}

	var store *auth.Store
	switch {
	case baseURL != "":
		timeout, err := parseKYCFileStoreTimeout(getenv("KYC_FILE_STORE_TIMEOUT"))
		if err != nil {
			return nil, err
		}
		maxBytes, err := parseKYCFileStoreMaxBytes(getenv("KYC_FILE_STORE_MAX_BYTES"))
		if err != nil {
			return nil, err
		}
		files, err := auth.NewHTTPKYCFileStore(baseURL, strings.TrimSpace(getenv("KYC_FILE_STORE_TOKEN")), timeout, maxBytes)
		if err != nil {
			return nil, err
		}
		store, err = auth.NewStoreWithFileStore(pool, files)
		if err != nil {
			return nil, err
		}
	case filesDir != "":
		store, err = auth.NewStoreWithFiles(pool, filesDir)
		if err != nil {
			return nil, err
		}
	default:
		store = auth.NewStore(pool)
	}
	return store.WithKYCExpiry(ttl).WithLivenessChecker(auth.ManualLivenessChecker{}), nil
}

func parseKYCFileStoreTimeout(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return defaultKYCFileStoreTimeout, nil
	}
	timeout, err := time.ParseDuration(raw)
	if err != nil || timeout <= 0 {
		return 0, fmt.Errorf("auth: KYC_FILE_STORE_TIMEOUT must be a positive duration")
	}
	return timeout, nil
}

func parseKYCFileStoreMaxBytes(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return defaultKYCFileStoreMaxBytes, nil
	}
	maxBytes, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || maxBytes <= 0 {
		return 0, fmt.Errorf("auth: KYC_FILE_STORE_MAX_BYTES must be a positive int64")
	}
	return maxBytes, nil
}

func main() {
	cfg, err := config.LoadString(os.Getenv("SERVICE_CONFIG"))
	if err != nil {
		log.Fatalf("auth: invalid config: %v", err)
	}
	indexKey, err := parseAuthKYCIndexKey(os.Getenv("KYC_INDEX_KEY"), authProductionEnvironment(os.Getenv))
	if err != nil {
		log.Fatal(err)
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

	adminToken := strings.TrimSpace(os.Getenv("ADMIN_TOKEN"))
	if adminToken == "" {
		log.Fatal("auth: ADMIN_TOKEN is required")
	}
	store, err := newAuthStore(pool, os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	svc := auth.NewService(store).WithKYCIndexKey(indexKey)
	if len(indexKey) > 0 {
		checkCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := svc.EnsureKYCIndexKey(checkCtx); err != nil {
			log.Fatalf("auth: verify kyc index key: %v", err)
		}
	}
	ledgerStore := ledger.NewStore(ledgerPool)
	handler := api.HealthMux(newHandler(svc, ledgerStore, adminToken), func(ctx context.Context) error {
		if err := pool.Ping(ctx); err != nil {
			return err
		}
		return ledgerPool.Ping(ctx)
	})
	srv := &http.Server{
		Addr: cfg.ListenAddress, Handler: handler,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
	}
	stopSignals, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	serveErrors := make(chan error, 1)
	go func() { serveErrors <- srv.ListenAndServe() }()
	log.Printf("auth: listening on %s", cfg.ListenAddress)
	select {
	case err := <-serveErrors:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("auth: serve: %v", err)
		}
	case <-stopSignals.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Fatalf("auth: shutdown: %v", err)
		}
	}
}
