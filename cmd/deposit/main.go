// Command deposit exposes deposit ordering and callback processing over HTTP.
package main

import (
	"bcgame/internal/config"
	"bcgame/internal/deposit"
	"bcgame/internal/httplog"
	"bcgame/internal/ledger"
	"context"
	"encoding/json"
	"log"
	"log/slog"
	"net/http"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"
)

const defaultDepositDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=deposit"
const defaultLedgerDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"

type handler struct {
	deposit *deposit.Store
	ledger  *ledger.Store
}

func newHandler(d *deposit.Store, lg *ledger.Store) http.Handler {
	h := &handler{deposit: d, ledger: lg}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /deposit-orders", h.createOrder)
	mux.HandleFunc("POST /deposit-callbacks", h.processCallback)
	mux.HandleFunc("POST /internal/retry-uncredited", h.retryUncredited)
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	return httplog.Middleware(logger, mux)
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
	var body struct {
		TenantID       string `json:"tenant_id"`
		ChannelID      string `json:"channel_id"`
		ChannelOrderID string `json:"channel_order_id"`
		OrderID        string `json:"order_id"`
		EventType      string `json:"event_type"`
		AmountMinor    int64  `json:"amount_minor"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if err := h.deposit.ProcessCallback(r.Context(), h.ledger, body.TenantID, body.ChannelID, body.ChannelOrderID, body.OrderID, body.EventType, body.AmountMinor); err != nil {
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

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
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

	d := deposit.NewStore(depositPool)
	lg := ledger.NewStore(ledgerPool)
	srv := &http.Server{Addr: cfg.ListenAddress, Handler: newHandler(d, lg)}
	log.Printf("deposit: listening on %s", cfg.ListenAddress)
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}
