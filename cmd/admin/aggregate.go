package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"bcgame/internal/api"
	"bcgame/internal/deposit"
	"bcgame/internal/ledger"
	"bcgame/internal/recon"
	"bcgame/internal/withdraw"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"
)

const (
	maxAggregateJSONBytes = 1 << 20
	maxAggregateCSVBytes  = 1 << 20
	maxAggregateFormBytes = maxAggregateCSVBytes + 64<<10
)

type commandHandler struct {
	http.Handler
	aggregatePool *pgxpool.Pool
	extraPools    []*pgxpool.Pool
}

func (h *commandHandler) Close() error {
	h.aggregatePool.Close()
	for _, pool := range h.extraPools {
		pool.Close()
	}
	return nil
}

func withAdminRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := api.RequestIDFromContext(r.Context())
		if requestID == "" {
			requestID = ulid.Make().String()
		}
		next.ServeHTTP(&adminErrorWriter{ResponseWriter: w, requestID: requestID}, r)
	})
}

type adminErrorWriter struct {
	http.ResponseWriter
	requestID string
	patched   bool
}

func (w *adminErrorWriter) WriteHeader(status int) {
	w.Header().Set(api.RequestIDHeader, w.requestID)
	w.ResponseWriter.WriteHeader(status)
}

func (w *adminErrorWriter) Write(body []byte) (int, error) {
	if !w.patched {
		w.patched = true
		var envelope map[string]json.RawMessage
		if json.Unmarshal(body, &envelope) == nil && envelope["error"] != nil {
			if _, exists := envelope["request_id"]; !exists {
				envelope["request_id"], _ = json.Marshal(w.requestID)
				if encoded, err := json.Marshal(envelope); err == nil {
					_, err = w.ResponseWriter.Write(append(encoded, '\n'))
					return len(body), err
				}
			}
		}
	}
	return w.ResponseWriter.Write(body)
}

type adminAggregate struct {
	actor         string
	withdrawals   *withdraw.Store
	deposits      *deposit.Store
	ledger        *ledger.Store
	recon         *recon.Store
	adapters      map[string]withdraw.PayoutAdapter
	aggregatePool *pgxpool.Pool
}

func newAdminAggregate(actor string, withdrawals *withdraw.Store, deposits *deposit.Store, lg *ledger.Store, reconStore *recon.Store, adapters map[string]withdraw.PayoutAdapter, pool *pgxpool.Pool) *adminAggregate {
	return &adminAggregate{
		actor: actor, withdrawals: withdrawals, deposits: deposits, ledger: lg,
		recon: reconStore, adapters: adapters, aggregatePool: pool,
	}
}

func newAggregatePool(pool *pgxpool.Pool, schemas schemaConfig) (*pgxpool.Pool, error) {
	config := pool.Config().Copy()
	config.ConnConfig.RuntimeParams["search_path"] = strings.Join([]string{
		schemas.Withdraw, schemas.Recon, schemas.Deposit, schemas.Ledger,
	}, ",")
	aggregatePool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil, fmt.Errorf("admin: create aggregate pool: %w", err)
	}
	return aggregatePool, nil
}

func payoutAdapters(raw string) (map[string]withdraw.PayoutAdapter, error) {
	raw = strings.TrimSpace(raw)
	production := strings.EqualFold(strings.TrimSpace(os.Getenv("APP_ENV")), "production")
	allowSandbox := strings.EqualFold(strings.TrimSpace(os.Getenv("ALLOW_SANDBOX_PAYOUT")), "true")
	if raw == "" {
		if production && !allowSandbox {
			return nil, errors.New("admin: sandbox payout is disabled in production; configure a real payout channel")
		}
		raw = "sandbox"
	}
	adapters := make(map[string]withdraw.PayoutAdapter)
	for _, name := range strings.Split(raw, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		switch name {
		case "sandbox":
			if production && !allowSandbox {
				return nil, errors.New("admin: sandbox payout is disabled in production")
			}
			adapters[name] = withdraw.SandboxAdapter{}
		default:
			return nil, fmt.Errorf("admin: unknown payout channel %q", name)
		}
	}
	if len(adapters) == 0 {
		return nil, errors.New("admin: PAYOUT_CHANNELS lists no channels")
	}
	return adapters, nil
}

func (a *adminAggregate) registerRoutes(mux *http.ServeMux) {
	a.registerDiffRoutes(mux)
	mux.HandleFunc("POST /v1/admin/withdrawals/{id}/approve", a.approveWithdrawal)
	mux.HandleFunc("POST /v1/admin/withdrawals/{id}/reject", a.rejectWithdrawal)
	mux.HandleFunc("POST /v1/admin/withdrawals/{id}/payout", a.startPayout)
	mux.HandleFunc("GET /v1/admin/withdrawals/{id}/payout", a.queryPayout)
	mux.HandleFunc("POST /v1/admin/recon/batches/import", a.importReconBatch)
	mux.HandleFunc("GET /v1/admin/recon/entries", a.listReconEntries)
	mux.HandleFunc("POST /v1/admin/recon/entries/{id}/close", a.closeReconEntry)
	mux.HandleFunc("GET /v1/admin/recon/integrity", a.listIntegrityFindings)
	mux.HandleFunc("POST /v1/admin/recon/integrity/{id}/close", a.closeIntegrityFinding)
	a.registerPayeeRoutes(mux)
}

// registerReconDepthRoutes keeps W28's recon.* permission matrix separate from
// W26's frozen internal/admin route dictionary. Each route still uses W26's
// server-side actor, database-backed authorization and request audit.
func (a *adminAggregate) registerReconDepthRoutes(mux *http.ServeMux, authorize func(string) func(http.Handler) http.Handler) {
	mux.Handle("POST /v1/admin/recon/withdrawals/import", authorize("recon.import")(http.HandlerFunc(a.importWithdrawalReconBatch)))
	mux.Handle("GET /v1/admin/recon/aging", authorize("recon.view")(http.HandlerFunc(a.reconAging)))
	mux.Handle("GET /v1/admin/recon/recovery", authorize("recon.view")(http.HandlerFunc(a.reconRecovery)))
}

func (a *adminAggregate) importWithdrawalReconBatch(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxAggregateFormBytes)
	if err := r.ParseMultipartForm(maxAggregateCSVBytes); err != nil {
		writeAggregateMultipartError(w, r, err)
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "file is required")
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxAggregateCSVBytes+1))
	if err != nil {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "could not read CSV file")
		return
	}
	if len(data) > maxAggregateCSVBytes {
		writeAggregateError(w, r, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "CSV exceeds 1 MiB")
		return
	}
	batchID, err := a.recon.ImportWithdrawalCSV(r.Context(), recon.ImportInput{
		TenantID: strings.TrimSpace(r.FormValue("tenant_id")), ChannelID: strings.TrimSpace(r.FormValue("channel_id")),
		BizDate: strings.TrimSpace(r.FormValue("biz_date")), FileName: header.Filename, CSV: data,
	})
	if err != nil {
		writeAggregateOperationError(w, r, http.StatusBadRequest, "RECON_IMPORT_FAILED", "withdrawal reconciliation import failed")
		return
	}
	writeAggregateJSON(w, http.StatusCreated, map[string]string{"batch_id": batchID})
}

func (a *adminAggregate) reconAging(w http.ResponseWriter, r *http.Request) {
	tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if tenantID == "" {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	asOf := time.Now().UTC()
	if raw := strings.TrimSpace(r.URL.Query().Get("as_of")); raw != "" {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "as_of must be RFC3339")
			return
		}
		asOf = parsed.UTC()
	}
	buckets, err := a.recon.ReconAgingReport(r.Context(), tenantID, asOf)
	if err != nil {
		writeAggregateOperationError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to build reconciliation aging report")
		return
	}
	if buckets == nil {
		buckets = []recon.AgingBucket{}
	}
	writeAggregateJSON(w, http.StatusOK, buckets)
}

func (a *adminAggregate) reconRecovery(w http.ResponseWriter, r *http.Request) {
	tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if tenantID == "" {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	limit, ok := aggregateLimit(w, r)
	if !ok {
		return
	}
	items, err := a.recon.RecoveryQueue(r.Context(), tenantID, limit)
	if err != nil {
		writeAggregateOperationError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list reconciliation recovery queue")
		return
	}
	if items == nil {
		items = []recon.RecoveryItem{}
	}
	writeAggregateJSON(w, http.StatusOK, items)
}

func isReconDepthRoute(r *http.Request) bool {
	if r.URL.Path == "/v1/admin/recon/withdrawals/import" {
		return r.Method == http.MethodPost
	}
	if r.URL.Path == "/v1/admin/recon/aging" || r.URL.Path == "/v1/admin/recon/recovery" {
		return r.Method == http.MethodGet || r.Method == http.MethodHead
	}
	return false
}

func (a *adminAggregate) approveWithdrawal(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TenantID string `json:"tenant_id"`
	}
	if !decodeAggregateJSON(w, r, &body) {
		return
	}
	tenantID := authorizedRequestTenant(r, body.TenantID)
	if tenantID == "" {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	if err := a.withdrawals.ApproveWithdrawal(r.Context(), tenantID, r.PathValue("id"), a.actor, nil); err != nil {
		writeAggregateOperationError(w, r, http.StatusBadRequest, "WITHDRAWAL_APPROVE_FAILED", "withdrawal approval failed")
		return
	}
	writeAggregateJSON(w, http.StatusOK, map[string]string{"status": "approved"})
}

func (a *adminAggregate) rejectWithdrawal(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TenantID   string `json:"tenant_id"`
		RejectCode string `json:"reject_code"`
		RejectNote string `json:"reject_note"`
	}
	if !decodeAggregateJSON(w, r, &body) {
		return
	}
	tenantID := authorizedRequestTenant(r, body.TenantID)
	if tenantID == "" || strings.TrimSpace(body.RejectCode) == "" {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id and reject_code are required")
		return
	}
	if err := a.withdrawals.RejectWithdrawal(r.Context(), a.ledger, tenantID, r.PathValue("id"), body.RejectCode, body.RejectNote); err != nil {
		writeAggregateOperationError(w, r, http.StatusBadRequest, "WITHDRAWAL_REJECT_FAILED", "withdrawal rejection failed")
		return
	}
	writeAggregateJSON(w, http.StatusOK, map[string]string{"status": "rejected"})
}

func (a *adminAggregate) startPayout(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TenantID string `json:"tenant_id"`
		Channel  string `json:"channel"`
	}
	if !decodeAggregateJSON(w, r, &body) {
		return
	}
	tenantID := authorizedRequestTenant(r, body.TenantID)
	if tenantID == "" {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	adapter, channel, ok := a.resolveAdapter(w, r, body.Channel)
	if !ok {
		return
	}
	attempt, err := a.withdrawals.StartPayout(r.Context(), a.ledger, adapter, tenantID, r.PathValue("id"), channel, a.actor)
	if attempt.Status == withdraw.PayoutFailed {
		if refundErr := a.withdrawals.FailWithdrawal(r.Context(), a.ledger, tenantID, r.PathValue("id"), "WDR_PAYOUT_FAILED", attempt.ErrorCode); refundErr != nil {
			writeAggregateOperationError(w, r, http.StatusBadGateway, "PAYOUT_FAILED", "payout failed and refund could not be completed")
			return
		}
		err = nil
	}
	if err != nil {
		writeAggregateOperationError(w, r, http.StatusBadGateway, "PAYOUT_FAILED", "payout could not be completed")
		return
	}
	writeAggregateJSON(w, http.StatusOK, attempt)
}

func (a *adminAggregate) queryPayout(w http.ResponseWriter, r *http.Request) {
	tenantID := authorizedRequestTenant(r, r.URL.Query().Get("tenant_id"))
	if tenantID == "" {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	adapter, _, ok := a.resolveAdapter(w, r, r.URL.Query().Get("channel"))
	if !ok {
		return
	}
	attempt, err := a.withdrawals.ConfirmPayout(r.Context(), a.ledger, adapter, tenantID, r.PathValue("id"), a.actor)
	if err != nil {
		writeAggregateOperationError(w, r, http.StatusBadGateway, "PAYOUT_QUERY_FAILED", "payout query failed")
		return
	}
	writeAggregateJSON(w, http.StatusOK, attempt)
}

func (a *adminAggregate) resolveAdapter(w http.ResponseWriter, r *http.Request, channel string) (withdraw.PayoutAdapter, string, bool) {
	channel = strings.TrimSpace(channel)
	if channel == "" {
		channel = "sandbox"
	}
	adapter, ok := a.adapters[channel]
	if !ok || adapter == nil {
		writeAggregateError(w, r, http.StatusBadRequest, "PAYOUT_CHANNEL_UNKNOWN", "payout channel is not configured")
		return nil, "", false
	}
	return adapter, channel, true
}

func (a *adminAggregate) importReconBatch(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxAggregateFormBytes)
	if err := r.ParseMultipartForm(maxAggregateCSVBytes); err != nil {
		writeAggregateMultipartError(w, r, err)
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "file is required")
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxAggregateCSVBytes+1))
	if err != nil {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "could not read CSV file")
		return
	}
	if len(data) > maxAggregateCSVBytes {
		writeAggregateError(w, r, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "CSV exceeds 1 MiB")
		return
	}
	batchID, err := a.recon.ImportCSV(r.Context(), recon.ImportInput{
		TenantID: authorizedRequestTenant(r, r.FormValue("tenant_id")), ChannelID: r.FormValue("channel_id"),
		BizDate: r.FormValue("biz_date"), FileName: header.Filename, CSV: data,
	})
	if err != nil {
		writeAggregateOperationError(w, r, http.StatusBadRequest, "RECON_IMPORT_FAILED", "reconciliation import failed")
		return
	}
	writeAggregateJSON(w, http.StatusCreated, map[string]string{"batch_id": batchID})
}

func (a *adminAggregate) listReconEntries(w http.ResponseWriter, r *http.Request) {
	tenantID := authorizedRequestTenant(r, r.URL.Query().Get("tenant_id"))
	if tenantID == "" {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	matchResult := r.URL.Query().Get("match_result")
	switch matchResult {
	case "", recon.MatchMatched, recon.MatchPlatformOnly, recon.MatchAmountMismatch, recon.MatchChannelOnly:
	default:
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid match_result")
		return
	}
	limit, ok := aggregateLimit(w, r)
	if !ok {
		return
	}
	entries, err := a.recon.ListEntries(r.Context(), tenantID, recon.EntryFilter{
		BatchID: r.URL.Query().Get("batch_id"), MatchResult: matchResult, Limit: limit,
	})
	if err != nil {
		writeAggregateOperationError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list reconciliation entries")
		return
	}
	if entries == nil {
		entries = []recon.Entry{}
	}
	writeAggregateJSON(w, http.StatusOK, entries)
}

func (a *adminAggregate) closeReconEntry(w http.ResponseWriter, r *http.Request) {
	entryID, ok := aggregatePathID(w, r)
	if !ok {
		return
	}
	var body struct {
		TenantID   string `json:"tenant_id"`
		Resolution string `json:"resolution"`
	}
	if !decodeAggregateJSON(w, r, &body) {
		return
	}
	tenantID := authorizedRequestTenant(r, body.TenantID)
	if tenantID == "" || strings.TrimSpace(body.Resolution) == "" {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id and resolution are required")
		return
	}
	if err := a.recon.CloseEntry(r.Context(), tenantID, entryID, a.actor, body.Resolution); err != nil {
		writeAggregateOperationError(w, r, http.StatusBadRequest, "RECON_CLOSE_FAILED", "reconciliation entry could not be closed")
		return
	}
	writeAggregateJSON(w, http.StatusOK, map[string]string{"status": "closed"})
}

func (a *adminAggregate) listIntegrityFindings(w http.ResponseWriter, r *http.Request) {
	tenantID := authorizedRequestTenant(r, r.URL.Query().Get("tenant_id"))
	if tenantID == "" {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	limit, ok := aggregateLimit(w, r)
	if !ok {
		return
	}
	findings, err := a.recon.ListIntegrityFindings(r.Context(), tenantID, limit)
	if err != nil {
		writeAggregateOperationError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list integrity findings")
		return
	}
	if findings == nil {
		findings = []recon.IntegrityFinding{}
	}
	writeAggregateJSON(w, http.StatusOK, findings)
}

func (a *adminAggregate) closeIntegrityFinding(w http.ResponseWriter, r *http.Request) {
	findingID, ok := aggregatePathID(w, r)
	if !ok {
		return
	}
	var body struct {
		TenantID   string `json:"tenant_id"`
		Resolution string `json:"resolution"`
	}
	if !decodeAggregateJSON(w, r, &body) {
		return
	}
	tenantID := authorizedRequestTenant(r, body.TenantID)
	if tenantID == "" || strings.TrimSpace(body.Resolution) == "" {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id and resolution are required")
		return
	}
	if err := a.recon.CloseIntegrityFinding(r.Context(), tenantID, findingID, a.actor, body.Resolution); err != nil {
		writeAggregateOperationError(w, r, http.StatusBadRequest, "INTEGRITY_CLOSE_FAILED", "integrity finding could not be closed")
		return
	}
	writeAggregateJSON(w, http.StatusOK, map[string]string{"status": "closed"})
}

func decodeAggregateJSON(w http.ResponseWriter, r *http.Request, dest any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxAggregateJSONBytes)
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(dest); err != nil {
		writeAggregateMultipartError(w, r, err)
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid JSON body")
		return false
	}
	return true
}

func writeAggregateMultipartError(w http.ResponseWriter, r *http.Request, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeAggregateError(w, r, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "request body is too large")
		return
	}
	writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid request body")
}

func aggregatePathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid id")
		return 0, false
	}
	return id, true
}

func aggregateLimit(w http.ResponseWriter, r *http.Request) (int, bool) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return 100, true
	}
	limit, err := strconv.Atoi(raw)
	if err != nil || limit < 1 || limit > 200 {
		writeAggregateError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "limit must be 1..200")
		return 0, false
	}
	return limit, true
}

func writeAggregateOperationError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	slog.Error("admin aggregate operation failed", "request_id", api.RequestIDFromContext(r.Context()), "code", code)
	writeAggregateError(w, r, status, code, message)
}

func writeAggregateError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	requestID := api.RequestIDFromContext(r.Context())
	if requestID == "" {
		requestID = ulid.Make().String()
	}
	writeAggregateJSON(w, status, struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		RequestID string `json:"request_id"`
	}{Error: struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{Code: code, Message: message}, RequestID: requestID})
}

func writeAggregateJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
