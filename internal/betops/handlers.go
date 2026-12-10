package betops

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"bcgame/internal/admin"
	"bcgame/internal/api"

	"github.com/oklog/ulid/v2"
)

func (s *Store) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/admin/bets/search", s.handleSearchBets)
	mux.HandleFunc("GET /v1/admin/bets/{id}/snapshot", s.handleGetSnapshot)
	mux.HandleFunc("GET /v1/admin/bet-exceptions", s.handleListExceptions)
	mux.HandleFunc("POST /v1/admin/bet-exceptions", s.handleRaiseException)
	mux.HandleFunc("POST /v1/admin/bet-exceptions/{id}/claim", s.handleClaimException)
	mux.HandleFunc("POST /v1/admin/bet-exceptions/{id}/resolve", s.handleResolveException)
	mux.HandleFunc("POST /v1/admin/bet-exceptions/batch-resolve", s.handleBatchResolve)
	mux.HandleFunc("GET /v1/admin/bet-search-history", s.handleSearchHistory)
	mux.HandleFunc("POST /v1/admin/bets/supplement", s.handleSupplement)
	mux.HandleFunc("POST /v1/admin/bets/{id}/cancel", s.handleCancel)
	mux.HandleFunc("POST /v1/admin/bets/{id}/void", s.handleVoid)
	mux.HandleFunc("POST /v1/admin/bets/batch-cancel", s.handleBatchCancel)
	mux.HandleFunc("GET /v1/admin/bet-adjustments", s.handleListAdjustments)
	mux.HandleFunc("GET /v1/admin/bet-adjustments/{id}", s.handleGetAdjustment)
	mux.HandleFunc("POST /v1/admin/bets/{id}/recalc", s.handleRecalc)
	mux.HandleFunc("POST /v1/admin/bet-recalc-batches", s.handleStartBatch)
	mux.HandleFunc("POST /v1/admin/bet-recalc-batches/{id}/run", s.handleRunBatch)
	mux.HandleFunc("POST /v1/admin/bet-recalc-batches/{id}/cancel", s.handleCancelBatch)
	mux.HandleFunc("GET /v1/admin/bet-adjustment-stats", s.handleStats)
}

func (s *Store) actorAndTenant(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	actor, ok := admin.ActorFromContext(r.Context())
	if !ok || actor == "" {
		api.WriteError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "missing actor")
		return "", "", false
	}
	tenant := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if tenant == "" {
		api.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return "", "", false
	}
	return actor, tenant, true
}

func (s *Store) writeErr(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil {
		return false
	}
	var v *Violation
	if errors.As(err, &v) {
		status := v.HTTPStatus
		if status == 0 {
			status = http.StatusBadRequest
		}
		api.WriteError(w, r, status, v.Code, v.Detail)
		return true
	}
	api.WriteError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "operation failed")
	return true
}

func (s *Store) handleSearchBets(w http.ResponseWriter, r *http.Request) {
	actor, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	f := BetFilter{
		BetID: q.Get("bet_id"), RoundID: q.Get("round_id"), UserID: q.Get("user_id"),
		GameID: q.Get("game_id"), TableID: q.Get("table_id"), DeviceID: q.Get("device_id"),
		ClientIP: q.Get("client_ip"), Status: parseStatus(q.Get("status")), Cursor: q.Get("cursor"),
	}
	var err error
	if f.From, err = parseTime(q.Get("from")); err != nil {
		api.WriteError(w, r, http.StatusUnprocessableEntity, "BOB_QUERY_TIME_REQUIRED", "from must be RFC3339")
		return
	}
	if f.To, err = parseTime(q.Get("to")); err != nil {
		api.WriteError(w, r, http.StatusUnprocessableEntity, "BOB_QUERY_TIME_REQUIRED", "to must be RFC3339")
		return
	}
	if raw := q.Get("limit"); raw != "" {
		f.Limit, _ = strconv.Atoi(raw)
	}
	if raw := q.Get("min_amount"); raw != "" {
		f.MinAmount, _ = strconv.ParseInt(raw, 10, 64)
	}
	if raw := q.Get("max_amount"); raw != "" {
		f.MaxAmount, _ = strconv.ParseInt(raw, 10, 64)
	}
	page, err := s.QueryBets(r.Context(), tenant, f)
	if s.writeErr(w, r, err) {
		return
	}
	// Criteria-only audit (never store amounts): record the filter keys present.
	_ = s.RecordSearch(r.Context(), tenant, actor, filterCriteria(q), len(page.Bets))
	api.WritePage(w, r, page.Bets, page.NextCursor, page.HasMore)
}

func (s *Store) handleGetSnapshot(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	snap, err := s.GetSnapshot(r.Context(), tenant, r.PathValue("id"))
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, snap)
}

func (s *Store) handleListExceptions(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	status := ExceptionStatus(parseStatus(r.URL.Query().Get("status")))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, err := s.ListExceptions(r.Context(), tenant, status, limit)
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, items)
}

func (s *Store) handleRaiseException(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	var e Exception
	if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
		api.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid body")
		return
	}
	if e.ID == "" {
		e.ID = ulid.Make().String()
	}
	created, err := s.RaiseException(r.Context(), tenant, e)
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusCreated, created)
}

func (s *Store) handleClaimException(w http.ResponseWriter, r *http.Request) {
	actor, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	claimed, err := s.ClaimException(r.Context(), tenant, r.PathValue("id"), actor)
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, claimed)
}

func (s *Store) handleResolveException(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	var body struct {
		Conclusion string `json:"conclusion"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		api.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid body")
		return
	}
	resolved, err := s.ResolveException(r.Context(), tenant, r.PathValue("id"), body.Conclusion)
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, resolved)
}

func (s *Store) handleBatchResolve(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	var body struct {
		Conclusion string   `json:"conclusion"`
		IDs        []string `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		api.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid body")
		return
	}
	resolved, err := s.BatchResolve(r.Context(), tenant, body.Conclusion, body.IDs)
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, resolved)
}

func (s *Store) handleSearchHistory(w http.ResponseWriter, r *http.Request) {
	actor, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	recs, err := s.ListSearchHistory(r.Context(), tenant, actor, limit)
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, recs)
}

// writeErr translates domain errors into the standard envelope. Returns true
// if an error response was written.

func parseTime(raw string) (time.Time, error) {
	if raw == "" {
		return time.Time{}, errors.New("missing time")
	}
	return time.Parse(time.RFC3339, raw)
}

func filterCriteria(q map[string][]string) map[string]any {
	out := map[string]any{}
	for _, key := range []string{"bet_id", "round_id", "user_id", "game_id", "table_id", "device_id", "status", "from", "to"} {
		if vals, ok := q[key]; ok && len(vals) > 0 && vals[0] != "" {
			out[key] = vals[0]
		}
	}
	return out
}

func parseStatus(raw string) int16 {
	if raw == "" {
		return 0
	}
	v, _ := strconv.ParseInt(raw, 10, 16)
	return int16(v)
}

func (s *Store) handleSupplement(w http.ResponseWriter, r *http.Request) {
	actor, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	var req SupplementRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		api.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid body")
		return
	}
	req.TenantID, req.OperatorID = tenant, actor
	adj, err := s.Supplement(r.Context(), req)
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusCreated, adj)
}

func (s *Store) handleCancel(w http.ResponseWriter, r *http.Request) {
	actor, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	var req CancelRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		api.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid body")
		return
	}
	req.TenantID, req.OperatorID, req.BetID = tenant, actor, r.PathValue("id")
	adj, err := s.CancelBet(r.Context(), req)
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, adj)
}

func (s *Store) handleVoid(w http.ResponseWriter, r *http.Request) {
	actor, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	var req CancelRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		api.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid body")
		return
	}
	req.TenantID, req.OperatorID, req.BetID = tenant, actor, r.PathValue("id")
	adj, err := s.VoidBet(r.Context(), req)
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, adj)
}

func (s *Store) handleBatchCancel(w http.ResponseWriter, r *http.Request) {
	actor, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	var batch BatchCancelRequest
	if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
		api.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid body")
		return
	}
	batch.TenantID, batch.OperatorID = tenant, actor
	for i := range batch.Items {
		batch.Items[i].TenantID = tenant
	}
	result, err := s.BatchCancel(r.Context(), batch)
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, result)
}

func (s *Store) handleGetAdjustment(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	adj, err := s.GetAdjustment(r.Context(), tenant, r.PathValue("id"))
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, adj)
}

func (s *Store) handleListAdjustments(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	items, err := s.ListAdjustments(r.Context(), tenant, 100)
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, items)
}

func (s *Store) handleRecalc(w http.ResponseWriter, r *http.Request) {
	actor, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	var req RecalcRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		api.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid body")
		return
	}
	req.TenantID, req.OperatorID, req.BetID = tenant, actor, r.PathValue("id")
	result, err := s.Recalc(r.Context(), req)
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, result)
}

func (s *Store) handleStartBatch(w http.ResponseWriter, r *http.Request) {
	actor, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	var batch BatchRecalcRequest
	if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
		api.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "invalid body")
		return
	}
	batch.TenantID, batch.OperatorID = tenant, actor
	prog, err := s.StartBatchRecalc(r.Context(), batch)
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusCreated, prog)
}

func (s *Store) handleRunBatch(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	prog, processed, err := s.RunBatchChunk(r.Context(), tenant, r.PathValue("id"))
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{"progress": prog, "processed": processed})
}

func (s *Store) handleCancelBatch(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	if err := s.SetBatchCancel(r.Context(), tenant, r.PathValue("id")); s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{"canceled": true})
}

func (s *Store) handleStats(w http.ResponseWriter, r *http.Request) {
	_, tenant, ok := s.actorAndTenant(w, r)
	if !ok {
		return
	}
	stats, err := s.GetAdjustmentStats(r.Context(), tenant)
	if s.writeErr(w, r, err) {
		return
	}
	api.WriteData(w, r, http.StatusOK, stats)
}

func (s *Store) ListAdjustments(ctx context.Context, tenantID string, limit int) ([]Adjustment, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `SELECT id,tenant_id,bet_id,adjust_seq,type,reason_code,
		COALESCE(reason_note,''),before_amount,after_amount,diff_minor,journal_no,status,requested_by,
		approved_at,related_ticket,created_at,executed_at FROM bet_adjustments
		WHERE tenant_id=$1 ORDER BY created_at DESC LIMIT $2`, tenantID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Adjustment
	for rows.Next() {
		var a Adjustment
		if err := rows.Scan(&a.ID, &a.TenantID, &a.BetID, &a.AdjustSeq, &a.Type, &a.ReasonCode, &a.ReasonNote,
			&a.BeforeAmount, &a.AfterAmount, &a.DiffMinor, &a.JournalNo, &a.Status, &a.RequestedBy,
			&a.ApprovedAt, &a.RelatedTicket, &a.CreatedAt, &a.ExecutedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	if out == nil {
		out = []Adjustment{}
	}
	return out, rows.Err()
}
