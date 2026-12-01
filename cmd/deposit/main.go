// Command deposit exposes deposit ordering and callback processing over HTTP.
package main

import (
	"bcgame/internal/admin"
	"bcgame/internal/api"
	"bcgame/internal/config"
	"bcgame/internal/deposit"
	"bcgame/internal/httplog"
	"bcgame/internal/ledger"
	"bcgame/internal/promo"
	"bcgame/internal/recon"
	"context"
	"encoding/json"
	"errors"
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

const defaultDepositDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=deposit"
const defaultLedgerDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
const defaultReconDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=recon,deposit"
const defaultPromoDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=promo"
const maxReconCSVSize = 1 << 20

type handler struct {
	deposit          *deposit.Store
	ledger           *ledger.Store
	recon            *recon.Store
	reconRunner      *recon.StatementRunner
	adminStore       *admin.Store
	adminActor       string
	adapters         map[string]deposit.Adapter
	callbackVerifier *deposit.CallbackVerifier
	operators        map[string]string
	next             http.Handler
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.next.ServeHTTP(w, r)
}

func newHandler(d *deposit.Store, lg *ledger.Store, r *recon.Store, adapters map[string]deposit.Adapter, adminToken string, operators map[string]string, verifier *deposit.CallbackVerifier) http.Handler {
	h := &handler{deposit: d, ledger: lg, recon: r, adapters: adapters, callbackVerifier: verifier, operators: operators}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /deposit-orders", h.createOrder)
	mux.HandleFunc("POST /deposit-callbacks", h.processCallback)
	mux.HandleFunc("POST /internal/retry-uncredited", h.retryUncredited)
	mux.HandleFunc("POST /internal/sweep-deposits", h.sweepDeposits)
	mux.HandleFunc("GET /internal/deposit-diffs", h.listDiffs)
	mux.HandleFunc("GET /internal/deposit-diffs/stats", h.diffStats)
	mux.HandleFunc("POST /internal/deposit-diffs/{id}/request-credit", h.requestCredit)
	mux.HandleFunc("POST /internal/deposit-diffs/{id}/approve-credit", h.approveCredit)
	mux.HandleFunc("POST /internal/deposit-diffs/{id}/reject", h.rejectDiff)
	mux.HandleFunc("POST /internal/recon/run", h.runRecon)
	mux.HandleFunc("POST /v1/admin/recon/batches/import", h.importReconBatch)
	mux.HandleFunc("GET /v1/admin/recon/entries", h.listReconEntries)
	mux.HandleFunc("POST /v1/admin/recon/entries/{id}/close", h.closeReconEntry)
	// The import route requires a named operator even when other admin routes
	// fall back to the shared service token. Enforce this at the route itself.
	importOperators := make(map[string]string, len(operators))
	for token, actor := range operators {
		if token != adminToken {
			importOperators[token] = actor
		}
	}
	mux.Handle("POST /v1/admin/deposit-addresses", admin.AuthenticateOperators(importOperators, http.HandlerFunc(h.importDepositAddresses)))
	mux.Handle("POST /v1/admin/deposit-addresses/checkpoint", admin.AuthenticateOperators(importOperators, http.HandlerFunc(h.setChainCheckpoint)))
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	h.next = httplog.Middleware(logger, h.guardAdmin(adminToken, mux))
	return h
}

// guardAdmin requires the operator bearer token for /internal/ and /v1/admin/
// surfaces. User-facing orders and channel callbacks stay open (the latter are
// authenticated by channel signature in production).
func (h *handler) guardAdmin(token string, next http.Handler) http.Handler {
	authenticated := admin.Authenticate(token, "deposit-admin", next)
	var operatorAuth http.Handler
	if len(h.operators) > 0 {
		operatorAuth = admin.AuthenticateOperators(h.operators, next)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/internal/") || strings.HasPrefix(r.URL.Path, "/v1/admin/") {
			if r.URL.Path == "/internal/recon/run" && h.adminStore != nil {
				actor := strings.TrimSpace(h.adminActor)
				if actor == "" {
					actor = "deposit-admin"
				}
				authorized := h.adminStore.Authorize("recon.run")(next)
				admin.Audit(h.adminStore, admin.Authenticate(token, actor, authorized)).ServeHTTP(w, r)
				return
			}
			if operatorAuth != nil {
				operatorAuth.ServeHTTP(w, r)
				return
			}
			authenticated.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *handler) createOrder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TenantID       string `json:"tenant_id"`
		UserID         string `json:"user_id"`
		ChannelID      string `json:"channel_id"`
		Currency       string `json:"currency"`
		AmountMinor    int64  `json:"amount_minor"`
		IdempotencyKey string `json:"idempotency_key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if body.IdempotencyKey == "" {
		http.Error(w, "idempotency_key is required", http.StatusBadRequest)
		return
	}
	orderID, err := h.deposit.CreateDepositOrder(r.Context(), body.TenantID, body.UserID, body.ChannelID, body.Currency, body.AmountMinor, body.IdempotencyKey)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"order_id": orderID})
}

func (h *handler) processCallback(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	var payload struct {
		TenantID       string `json:"tenant_id"`
		ChannelID      string `json:"channel_id"`
		ChannelOrderID string `json:"channel_order_id"`
		OrderID        string `json:"order_id"`
		EventType      string `json:"event_type"`
		AmountMinor    int64  `json:"amount_minor"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if err := h.callbackVerifier.VerifyRequest(r, payload.ChannelID, body); err != nil {
		http.Error(w, "invalid callback signature", http.StatusUnauthorized)
		return
	}
	if err := h.deposit.ProcessCallback(r.Context(), h.ledger, payload.TenantID, payload.ChannelID, payload.ChannelOrderID, payload.OrderID, payload.EventType, payload.AmountMinor); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// retryUncredited is the sweeper entry for orders stuck at 已支付未入账 after a
// ledger outage; internal only (no auth layer yet, never exposed publicly).
func (h *handler) retryUncredited(w http.ResponseWriter, r *http.Request) {
	scanned, credited, err := h.deposit.RetryUncredited(r.Context(), h.ledger, 100)
	resp := map[string]any{"scanned": scanned, "credited": credited}
	if err != nil {
		resp["last_error"] = err.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}

// sweepDeposits reconciles open deposits against the channel's authoritative
// state (DEP-024), the cron fallback for missing callbacks. The body may be
// empty or {"limit":N}; the response is the sweep stats. Internal only (no
// auth layer yet, never exposed publicly).
func (h *handler) sweepDeposits(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Limit int `json:"limit"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	stats, err := h.deposit.SweepOpenDeposits(r.Context(), h.ledger, h.adapters, body.Limit)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

// listDiffs lists the tenant's deposit discrepancies; status=0 means all.
// Internal only (no auth layer yet).
func (h *handler) listDiffs(w http.ResponseWriter, r *http.Request) {
	tenantID := r.URL.Query().Get("tenant_id")
	if tenantID == "" {
		http.Error(w, "tenant_id is required", http.StatusBadRequest)
		return
	}
	status := int16(0)
	if s := r.URL.Query().Get("status"); s != "" {
		v, err := strconv.ParseInt(s, 10, 16)
		if err != nil {
			http.Error(w, "invalid status", http.StatusBadRequest)
			return
		}
		status = int16(v)
	}
	var before *time.Time
	if raw := r.URL.Query().Get("created_before"); raw != "" {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			http.Error(w, "created_before must be RFC3339", http.StatusBadRequest)
			return
		}
		before = &parsed
	}
	var diffs []deposit.Diff
	var err error
	if before == nil {
		diffs, err = h.deposit.ListDiffs(r.Context(), tenantID, status, 100)
	} else {
		diffs, err = h.deposit.ListDiffsBefore(r.Context(), tenantID, status, *before, 100)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, diffs)
}

func (h *handler) diffStats(w http.ResponseWriter, r *http.Request) {
	tenantID := r.URL.Query().Get("tenant_id")
	if tenantID == "" {
		http.Error(w, "tenant_id is required", http.StatusBadRequest)
		return
	}
	counts, err := h.deposit.DiffStatusCounts(r.Context(), tenantID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, counts)
}

func (h *handler) importReconBatch(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxReconCSVSize+64<<10)
	if err := r.ParseMultipartForm(maxReconCSVSize); err != nil {
		http.Error(w, "invalid multipart form", http.StatusBadRequest)
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "file is required", http.StatusBadRequest)
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxReconCSVSize+1))
	if err != nil {
		http.Error(w, "read CSV", http.StatusBadRequest)
		return
	}
	if len(data) > maxReconCSVSize {
		http.Error(w, "CSV exceeds 1 MiB", http.StatusBadRequest)
		return
	}
	batchID, err := h.recon.ImportCSV(r.Context(), recon.ImportInput{
		TenantID: r.FormValue("tenant_id"), ChannelID: r.FormValue("channel_id"),
		BizDate: r.FormValue("biz_date"), FileName: header.Filename, CSV: data,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"batch_id": batchID})
}

func (h *handler) listReconEntries(w http.ResponseWriter, r *http.Request) {
	tenantID := r.URL.Query().Get("tenant_id")
	if tenantID == "" {
		http.Error(w, "tenant_id is required", http.StatusBadRequest)
		return
	}
	result := r.URL.Query().Get("match_result")
	switch result {
	case "", recon.MatchMatched, recon.MatchPlatformOnly, recon.MatchAmountMismatch, recon.MatchChannelOnly:
	default:
		http.Error(w, "invalid match_result", http.StatusBadRequest)
		return
	}
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			http.Error(w, "invalid limit", http.StatusBadRequest)
			return
		}
		limit = parsed
	}
	entries, err := h.recon.ListEntries(r.Context(), tenantID, recon.EntryFilter{
		BatchID: r.URL.Query().Get("batch_id"), MatchResult: result, Limit: limit,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, entries)
}

func (h *handler) closeReconEntry(w http.ResponseWriter, r *http.Request) {
	entryID, ok := parseEntryID(w, r)
	if !ok {
		return
	}
	var body struct {
		TenantID   string `json:"tenant_id"`
		Resolution string `json:"resolution"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	operatorID, ok := operatorFromRequest(w, r)
	if !ok {
		return
	}
	if err := h.recon.CloseEntry(r.Context(), body.TenantID, entryID, operatorID, body.Resolution); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "closed"})
}

// requestCredit asks for a manual credit (diff 1 → 2, recorded submitter).
func (h *handler) requestCredit(w http.ResponseWriter, r *http.Request) {
	diffID, ok := parseDiffID(w, r)
	if !ok {
		return
	}
	var body struct {
		TenantID string `json:"tenant_id"`
		Reason   string `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	operatorID, ok := operatorFromRequest(w, r)
	if !ok {
		return
	}
	if err := h.deposit.RequestManualCredit(r.Context(), body.TenantID, diffID, operatorID, body.Reason); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// approveCredit is the second-operator review: credits SUSPENSE → user wallet
// (diff 2 → 3, order 7 → 4).
func (h *handler) approveCredit(w http.ResponseWriter, r *http.Request) {
	diffID, ok := parseDiffID(w, r)
	if !ok {
		return
	}
	var body struct {
		TenantID string `json:"tenant_id"`
		Note     string `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	operatorID, ok := operatorFromRequest(w, r)
	if !ok {
		return
	}
	if err := h.deposit.ApproveManualCredit(r.Context(), h.ledger, body.TenantID, diffID, operatorID, body.Note); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// rejectDiff closes a diff without crediting; a parked order is closed too.
func (h *handler) rejectDiff(w http.ResponseWriter, r *http.Request) {
	diffID, ok := parseDiffID(w, r)
	if !ok {
		return
	}
	var body struct {
		TenantID string `json:"tenant_id"`
		Reason   string `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	operatorID, ok := operatorFromRequest(w, r)
	if !ok {
		return
	}
	if err := h.deposit.RejectDiff(r.Context(), body.TenantID, diffID, operatorID, body.Reason); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// parseDiffID extracts the {id} path value, writing a 400 on bad input.
func parseDiffID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "invalid diff id", http.StatusBadRequest)
		return 0, false
	}
	return id, true
}

func parseEntryID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "invalid entry id", http.StatusBadRequest)
		return 0, false
	}
	return id, true
}

// operatorFromRequest returns the authenticated operator id; internal endpoints
// never trust a body-supplied operator.
func operatorFromRequest(w http.ResponseWriter, r *http.Request) (string, bool) {
	actor, ok := admin.ActorFromContext(r.Context())
	if !ok || strings.TrimSpace(actor) == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return "", false
	}
	return actor, true
}

// parseDepositOperators parses the token-to-operator map that replaces
// client-supplied operator ids on the internal reconciliation endpoints.
func parseDepositOperators(raw string) (map[string]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var tokens map[string]string
	if err := json.Unmarshal([]byte(raw), &tokens); err != nil {
		return nil, errors.New("deposit: DEPOSIT_OPERATORS must be a JSON object of token to operator")
	}
	if len(tokens) == 0 {
		return nil, errors.New("deposit: DEPOSIT_OPERATORS must not be empty")
	}
	for token, operator := range tokens {
		if strings.TrimSpace(token) == "" || strings.TrimSpace(operator) == "" {
			return nil, errors.New("deposit: DEPOSIT_OPERATORS entries must be non-empty")
		}
	}
	return tokens, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	_ = api.WriteJSON(w, status, v)
}

func main() {
	cfg, err := config.LoadString(os.Getenv("SERVICE_CONFIG"))
	if err != nil {
		log.Fatalf("deposit: invalid config: %v", err)
	}
	depositDSN := os.Getenv("DEPOSIT_DATABASE_URL")
	if depositDSN == "" {
		depositDSN = defaultDepositDSN
	}
	depositPool, err := pgxpool.New(context.Background(), depositDSN)
	if err != nil {
		log.Fatalf("deposit: connect: %v", err)
	}
	defer depositPool.Close()

	ledgerDSN := os.Getenv("LEDGER_DATABASE_URL")
	if ledgerDSN == "" {
		ledgerDSN = defaultLedgerDSN
	}
	ledgerPool, err := pgxpool.New(context.Background(), ledgerDSN)
	if err != nil {
		log.Fatalf("deposit: connect ledger: %v", err)
	}
	defer ledgerPool.Close()

	reconDSN := os.Getenv("RECON_DATABASE_URL")
	if reconDSN == "" {
		reconDSN = defaultReconDSN
	}
	reconPool, err := pgxpool.New(context.Background(), reconDSN)
	if err != nil {
		log.Fatalf("deposit: connect recon: %v", err)
	}
	defer reconPool.Close()

	promoDSN := os.Getenv("PROMO_DATABASE_URL")
	if promoDSN == "" {
		promoDSN = defaultPromoDSN
	}
	promoPool, err := pgxpool.New(context.Background(), promoDSN)
	if err != nil {
		log.Fatalf("deposit: connect promo: %v", err)
	}
	defer promoPool.Close()

	adminToken := strings.TrimSpace(os.Getenv("ADMIN_TOKEN"))
	if adminToken == "" {
		log.Fatal("deposit: ADMIN_TOKEN is required")
	}
	operators, err := parseDepositOperators(os.Getenv("DEPOSIT_OPERATORS"))
	if err != nil {
		log.Fatal(err)
	}

	lg := ledger.NewStore(ledgerPool)
	promoStore := promo.NewStore(promoPool)
	d := deposit.NewStoreWithHooks(depositPool, deposit.Hooks{
		Credited: func(ctx context.Context, tenantID, userID, currency, orderID string, creditMinor int64) error {
			_, err := promoStore.EvaluateDeposit(ctx, lg, tenantID, userID, currency, creditMinor, orderID)
			return err
		},
	})
	r := recon.NewStore(reconPool, d)
	adapters, err := loadDepositAdapters(depositPool)
	if err != nil {
		log.Fatalf("deposit: channel adapters: %v", err)
	}
	sources, err := loadReconSources(os.Getenv("RECON_SOURCES"))
	if err != nil {
		log.Fatal("deposit: invalid reconciliation source configuration")
	}
	secrets, err := deposit.ParseCallbackSecrets(os.Getenv("DEPOSIT_CALLBACK_SECRETS"))
	if err != nil {
		log.Fatal("deposit: invalid callback secrets")
	}
	verifier, err := deposit.NewCallbackVerifier(secrets)
	if err != nil {
		log.Fatal("deposit: callback secrets are required")
	}
	serviceHandler := newHandler(d, lg, r, adapters, adminToken, operators, verifier).(*handler)
	adminSchema := strings.TrimSpace(os.Getenv("RECON_ADMIN_SCHEMA"))
	if adminSchema == "" {
		adminSchema = "admin"
	}
	auditSchema := strings.TrimSpace(os.Getenv("RECON_AUDIT_SCHEMA"))
	if auditSchema == "" {
		auditSchema = "report"
	}
	adminActor := strings.TrimSpace(os.Getenv("RECON_ADMIN_ACTOR"))
	if adminActor == "" {
		adminActor = "deposit-admin"
	}
	// The recon RBAC gate and its report audit are independent of the address
	// import grant and audit in the deposit database.
	adminStore, err := admin.NewStore(reconPool, admin.Config{
		DepositSchema: "deposit", WithdrawSchema: "withdraw", GameSchema: "game",
		AuthSchema: "auth", AuditSchema: auditSchema, AdminSchema: adminSchema,
		BootstrapActor: adminActor,
	})
	if err != nil {
		log.Fatal("deposit: invalid reconciliation admin schema")
	}
	serviceHandler.adminStore = adminStore
	serviceHandler.adminActor = adminActor
	if len(sources) > 0 {
		serviceHandler.reconRunner, err = recon.NewStatementRunner(r, recon.NewHTTPStatementFetcher(10*time.Second), sources, nil)
		if err != nil {
			log.Fatal("deposit: invalid reconciliation runner")
		}
	}
	handler := api.HealthMux(serviceHandler, func(ctx context.Context) error {
		if err := depositPool.Ping(ctx); err != nil {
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
	log.Printf("deposit: listening on %s", cfg.ListenAddress)
	select {
	case err := <-serveErrors:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("deposit: serve: %v", err)
		}
	case <-stopSignals.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Fatalf("deposit: shutdown: %v", err)
		}
	}
}
