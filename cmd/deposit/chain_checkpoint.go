package main

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"bcgame/internal/deposit"
)

// setChainCheckpoint records the verified (height, hash) block id the TRON
// scanner continues from, the operator half of the readiness gate: importing
// addresses without a checkpoint leaves the scanner without a trusted starting
// point, and the gateway will not issue while the cursor has no hash.
//
// Authorization and auditability follow the address-import model exactly: the
// actor comes from the authenticated operator token, a (actor, tenant_id) grant
// in deposit_address_import_grants is required, and the audit row commits in the
// same transaction as the cursor upsert. External (rg) audit stores are not
// consulted.
//
// A checkpoint above the stored height is a forward jump that would skip the
// blocks in between: it is refused with 400 unless the body sets
// allow_forward_jump=true. Rewinds and equal-height re-anchors pass without the
// flag, and every overwrite audits the replaced (height, hash).
func (h *handler) setChainCheckpoint(w http.ResponseWriter, r *http.Request) {
	actor, ok := operatorFromRequest(w, r)
	if !ok {
		return
	}
	var body struct {
		TenantID         string `json:"tenant_id"`
		Chain            string `json:"chain"`
		Height           int64  `json:"height"`
		Hash             string `json:"hash"`
		SourceRef        string `json:"source_ref"`
		AllowForwardJump bool   `json:"allow_forward_jump"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAddressImportBody))
	if err := decoder.Decode(&body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		http.Error(w, "body must contain one JSON object", http.StatusBadRequest)
		return
	}
	tenantID := strings.TrimSpace(body.TenantID)
	if tenantID == "" {
		http.Error(w, "tenant_id is required", http.StatusBadRequest)
		return
	}
	chain := strings.TrimSpace(body.Chain)
	if chain == "" {
		http.Error(w, "chain is required", http.StatusBadRequest)
		return
	}
	if chain != deposit.ChainTRC20 {
		http.Error(w, "unsupported chain", http.StatusBadRequest)
		return
	}
	overwrite, err := h.deposit.SetChainCheckpointAsOperator(r.Context(), actor, tenantID, chain,
		body.Height, body.Hash, strings.TrimSpace(body.SourceRef), body.AllowForwardJump)
	switch {
	case errors.Is(err, deposit.ErrAddressImportForbidden):
		http.Error(w, "chain checkpoint permission denied", http.StatusForbidden)
		return
	case errors.Is(err, deposit.ErrCheckpointInvalid):
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	case err != nil:
		slog.ErrorContext(r.Context(), "chain checkpoint write failed", "error", err)
		http.Error(w, "chain checkpoint failed", http.StatusInternalServerError)
		return
	}
	normalized, err := deposit.NormalizeBlockHash(body.Hash)
	if err != nil {
		// Already validated by the store; keep the response honest anyway.
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "ok",
		"chain":     chain,
		"height":    body.Height,
		"hash":      normalized,
		"overwrite": overwrite,
	})
}
