// Command withdraw exposes withdrawal creation and rejection over HTTP.
package main

import (
	"bcgame/internal/admin"
	"bcgame/internal/api"
	"bcgame/internal/config"
	"bcgame/internal/httplog"
	"bcgame/internal/ledger"
	"bcgame/internal/withdraw"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const defaultWithdrawDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=withdraw"
const defaultLedgerDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"

type handler struct {
	withdraw   *withdraw.Store
	ledger     *ledger.Store
	adapters   map[string]withdraw.PayoutAdapter
	adminActor string
}

func newHandler(w *withdraw.Store, lg *ledger.Store, adapters map[string]withdraw.PayoutAdapter, adminToken, adminActor string) http.Handler {
	if strings.TrimSpace(adminActor) == "" {
		adminActor = "withdraw-admin"
	}
	h := &handler{withdraw: w, ledger: lg, adapters: adapters, adminActor: adminActor}
	adminOnly := func(next http.HandlerFunc) http.Handler {
		return admin.Authenticate(adminToken, adminActor, next)
	}
	mux := http.NewServeMux()
	mux.Handle("POST /withdraw-orders", adminOnly(h.createOrder))
	mux.Handle("POST /withdraw-orders/{id}/reject", adminOnly(h.rejectOrder))
	mux.Handle("POST /v1/admin/withdrawals/{id}/approve", adminOnly(h.approveOrder))
	mux.Handle("POST /v1/admin/withdrawals/{id}/payout", adminOnly(h.startPayout))
	mux.Handle("GET /v1/admin/withdrawals/{id}/payout", adminOnly(h.queryPayout))
	mux.Handle("GET /internal/payout-pending", adminOnly(h.listPayoutPending))
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	return httplog.Middleware(logger, mux)
}

// payoutAdaptersFromEnv builds the channel registry from PAYOUT_CHANNELS
// (comma separated, default "sandbox") and PAYOUT_HTTP_CHANNELS. HTTP channels
// may also be named in PAYOUT_CHANNELS; unknown names fail fast instead of
// silently leaving their payouts unroutable.
func payoutAdaptersFromEnv(getenv func(string) string) (map[string]withdraw.PayoutAdapter, error) {
	httpConfigs, err := withdraw.ParseHTTPAdapterConfigs(getenv("PAYOUT_HTTP_CHANNELS"))
	if err != nil {
		return nil, err
	}
	raw := strings.TrimSpace(getenv("PAYOUT_CHANNELS"))
	production := strings.EqualFold(strings.TrimSpace(getenv("APP_ENV")), "production")
	allowSandbox := strings.EqualFold(strings.TrimSpace(getenv("ALLOW_SANDBOX_PAYOUT")), "true")
	if raw == "" {
		if production && !allowSandbox {
			if len(httpConfigs) == 0 {
				return nil, errors.New("sandbox payout is disabled in production; configure PAYOUT_HTTP_CHANNELS")
			}
			names := make([]string, 0, len(httpConfigs))
			for name := range httpConfigs {
				names = append(names, name)
			}
			sort.Strings(names)
			raw = strings.Join(names, ",")
		} else {
			raw = "sandbox"
		}
	}
	adapters := make(map[string]withdraw.PayoutAdapter)
	listed := false
	for _, name := range strings.Split(raw, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		listed = true
		switch name {
		case "sandbox":
			if production && !allowSandbox {
				return nil, errors.New("sandbox payout is disabled in production")
			}
			adapters[name] = withdraw.SandboxAdapter{}
		default:
			if _, ok := httpConfigs[name]; !ok {
				return nil, fmt.Errorf("unknown payout channel %q", name)
			}
		}
	}
	if !listed {
		return nil, errors.New("PAYOUT_CHANNELS lists no channels")
	}
	for name, cfg := range httpConfigs {
		if _, exists := adapters[name]; exists {
			return nil, fmt.Errorf("payout channel %q is already configured", name)
		}
		adapter, err := withdraw.NewHTTPAdapter(cfg)
		if err != nil {
			return nil, fmt.Errorf("withdraw: configure payout channel %q: %w", name, err)
		}
		adapters[name] = adapter
	}
	return adapters, nil
}

func (h *handler) createOrder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TenantID       string `json:"tenant_id"`
		UserID         string `json:"user_id"`
		PayeeID        string `json:"payee_id"`
		MethodID       string `json:"method_id"`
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
	if body.MethodID == "" {
		http.Error(w, "method_id is required", http.StatusBadRequest)
		return
	}
	orderID, feeMinor, err := h.withdraw.CreateWithdrawalOrderWithMethod(r.Context(), h.ledger, body.TenantID, body.UserID, body.PayeeID, body.MethodID, body.Currency, body.AmountMinor, body.IdempotencyKey)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"order_id": orderID, "fee_minor": feeMinor})
}

func (h *handler) rejectOrder(w http.ResponseWriter, r *http.Request) {
	orderID := r.PathValue("id")
	var body struct {
		TenantID   string `json:"tenant_id"`
		RejectCode string `json:"reject_code"`
		RejectNote string `json:"reject_note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if err := h.withdraw.RejectWithdrawal(r.Context(), h.ledger, body.TenantID, orderID, body.RejectCode, body.RejectNote); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "rejected"})
}

func (h *handler) approveOrder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TenantID   string `json:"tenant_id"`
		OperatorID string `json:"operator_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if err := h.withdraw.ApproveWithdrawal(r.Context(), body.TenantID, r.PathValue("id"), body.OperatorID, nil); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "approved"})
}

func (h *handler) startPayout(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TenantID string `json:"tenant_id"`
		Channel  string `json:"channel"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	adapter, ok := h.adapters[body.Channel]
	if !ok || adapter == nil {
		http.Error(w, "payout adapter is not configured", http.StatusBadRequest)
		return
	}
	attempt, err := h.withdraw.StartPayout(r.Context(), h.ledger, adapter, body.TenantID, r.PathValue("id"), body.Channel, h.adminActor)
	if attempt.Status == withdraw.PayoutFailed {
		if refundErr := h.withdraw.FailWithdrawal(r.Context(), h.ledger, body.TenantID, r.PathValue("id"), "WDR_PAYOUT_FAILED", attempt.ErrorCode); refundErr != nil {
			err = refundErr
		} else {
			err = nil
		}
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, attempt)
}

func (h *handler) queryPayout(w http.ResponseWriter, r *http.Request) {
	tenantID := r.URL.Query().Get("tenant_id")
	channel := r.URL.Query().Get("channel")
	if strings.TrimSpace(tenantID) == "" || strings.TrimSpace(channel) == "" {
		http.Error(w, "tenant_id and channel are required", http.StatusBadRequest)
		return
	}
	adapter, ok := h.adapters[channel]
	if !ok || adapter == nil {
		http.Error(w, "payout adapter is not configured", http.StatusBadRequest)
		return
	}
	attempt, err := h.withdraw.ConfirmPayout(r.Context(), h.ledger, adapter, tenantID, r.PathValue("id"), h.adminActor)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, attempt)
}

func (h *handler) listPayoutPending(w http.ResponseWriter, r *http.Request) {
	tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if tenantID == "" {
		http.Error(w, "tenant_id is required", http.StatusBadRequest)
		return
	}
	limit := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil {
			http.Error(w, "limit must be an integer", http.StatusBadRequest)
			return
		}
		limit = parsed
	}
	items, err := h.withdraw.ListPayoutPending(r.Context(), tenantID, limit)
	if err != nil {
		http.Error(w, "list payout pending failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Items []withdraw.PayoutPendingOrder `json:"items"`
	}{Items: items})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	_ = api.WriteJSON(w, status, v)
}

func main() {
	cfg, err := config.LoadString(os.Getenv("SERVICE_CONFIG"))
	if err != nil {
		log.Fatalf("withdraw: invalid config: %v", err)
	}
	withdrawDSN := os.Getenv("WITHDRAW_DATABASE_URL")
	if withdrawDSN == "" {
		withdrawDSN = defaultWithdrawDSN
	}
	wp, err := pgxpool.New(context.Background(), withdrawDSN)
	if err != nil {
		log.Fatalf("withdraw: connect: %v", err)
	}
	defer wp.Close()

	ledgerDSN := os.Getenv("LEDGER_DATABASE_URL")
	if ledgerDSN == "" {
		ledgerDSN = defaultLedgerDSN
	}
	lp, err := pgxpool.New(context.Background(), ledgerDSN)
	if err != nil {
		log.Fatalf("withdraw: connect ledger: %v", err)
	}
	defer lp.Close()

	adminToken := strings.TrimSpace(os.Getenv("ADMIN_TOKEN"))
	if adminToken == "" {
		log.Fatal("withdraw: ADMIN_TOKEN is required")
	}
	adminActor := strings.TrimSpace(os.Getenv("WITHDRAW_ADMIN_ACTOR"))
	if adminActor == "" {
		adminActor = "withdraw-admin"
	}

	adapters, err := payoutAdaptersFromEnv(os.Getenv)
	if err != nil {
		log.Fatalf("withdraw: %v", err)
	}

	handler := api.HealthMux(newHandler(withdraw.NewStore(wp), ledger.NewStore(lp), adapters, adminToken, adminActor), func(ctx context.Context) error {
		if err := wp.Ping(ctx); err != nil {
			return err
		}
		return lp.Ping(ctx)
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
	log.Printf("withdraw: listening on %s", cfg.ListenAddress)
	select {
	case err := <-serveErrors:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("withdraw: serve: %v", err)
		}
	case <-stopSignals.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Fatalf("withdraw: shutdown: %v", err)
		}
	}
}
