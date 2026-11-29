package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"bcgame/internal/recon"
)

func loadReconSources(raw string) ([]recon.Source, error) {
	if strings.TrimSpace(raw) == "" {
		return []recon.Source{}, nil
	}
	if len(raw) > maxReconCSVSize {
		return nil, errors.New("deposit: RECON_SOURCES exceeds 1 MiB")
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	var sources []recon.Source
	if err := decoder.Decode(&sources); err != nil {
		return nil, fmt.Errorf("deposit: invalid RECON_SOURCES JSON")
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("deposit: RECON_SOURCES must contain one JSON array")
	}
	if len(sources) > 100 {
		return nil, errors.New("deposit: RECON_SOURCES exceeds 100 sources")
	}
	if err := recon.ValidateSources(sources); err != nil {
		return nil, err
	}
	return sources, nil
}

func (h *handler) runRecon(w http.ResponseWriter, r *http.Request) {
	if h.reconRunner == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "reconciliation sources are not configured"})
		return
	}
	var request recon.RunRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	if err := decoder.Decode(&request); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "body must contain one JSON object"})
		return
	}
	report, err := h.reconRunner.Run(r.Context(), request)
	if errors.Is(err, recon.ErrSourceNotConfigured) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "reconciliation source is not configured"})
		return
	}
	if errors.Is(err, context.Canceled) {
		writeJSON(w, http.StatusRequestTimeout, map[string]string{"error": "reconciliation canceled"})
		return
	}
	if err != nil && report.Failed == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid reconciliation request"})
		return
	}
	status := http.StatusOK
	if report.Failed > 0 {
		status = http.StatusBadGateway
	}
	writeJSON(w, status, report)
}
