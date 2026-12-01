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

const (
	// maxAddressImportBatch bounds one offline batch so a single request cannot
	// become an unbounded insert loop.
	maxAddressImportBatch = 1000
	// maxAddressImportBody caps the request body around that batch.
	maxAddressImportBody = 256 << 10
)

// importDepositAddresses loads offline-generated collection addresses into the
// pool. The platform never holds private keys: only public addresses arrive here,
// and every one is validated (including its base58 checksum) before anything is
// written — an address that cannot match a decoded transfer would silently lose
// every payment sent to it.
//
// Re-importing a batch is idempotent: existing addresses are skipped, never
// re-bound, so a replay cannot move an address to another order.
func (h *handler) importDepositAddresses(w http.ResponseWriter, r *http.Request) {
	actor, ok := operatorFromRequest(w, r)
	if !ok {
		return
	}
	var body struct {
		TenantID  string   `json:"tenant_id"`
		Chain     string   `json:"chain"`
		Addresses []string `json:"addresses"`
		SourceRef string   `json:"source_ref"`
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
	if len(body.Addresses) == 0 {
		http.Error(w, "addresses is required", http.StatusBadRequest)
		return
	}
	if len(body.Addresses) > maxAddressImportBatch {
		http.Error(w, "addresses exceeds the batch limit", http.StatusBadRequest)
		return
	}
	for _, address := range body.Addresses {
		if err := deposit.ValidateCollectionAddress(chain, address); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	imported, err := h.deposit.ImportAddressesAsOperator(r.Context(), actor, tenantID, chain, body.Addresses, strings.TrimSpace(body.SourceRef))
	switch {
	case errors.Is(err, deposit.ErrAddressImportForbidden):
		http.Error(w, "address import permission denied", http.StatusForbidden)
		return
	case errors.Is(err, deposit.ErrAddressOwned):
		http.Error(w, "collection address already owned", http.StatusBadRequest)
		return
	case err != nil:
		slog.ErrorContext(r.Context(), "deposit address import failed", "error", err)
		http.Error(w, "address import failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{
		"imported": imported,
		"skipped":  len(body.Addresses) - imported,
	})
}
