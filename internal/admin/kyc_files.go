package admin

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"

	"bcgame/internal/auth"

	"github.com/jackc/pgx/v5"
)

type KYCDocumentOpener interface {
	OpenKYCDocument(context.Context, string, string, string) (io.ReadCloser, string, error)
}

func (s *Store) RegisterKYCFilesRoutes(opener KYCDocumentOpener) func(*http.ServeMux) {
	return func(mux *http.ServeMux) {
		mux.HandleFunc("GET /v1/admin/kyc/{id}/files/{kind}", func(w http.ResponseWriter, r *http.Request) {
			s.handleKYCFile(w, r, opener)
		})
	}
}

func (s *Store) handleKYCFile(w http.ResponseWriter, r *http.Request, opener KYCDocumentOpener) {
	kind := r.PathValue("kind")
	switch kind {
	case "front", "back", "selfie":
	default:
		writeKYCError(w, http.StatusBadRequest, "INVALID_REQUEST", "kind must be front, back or selfie")
		return
	}
	tenantID := authorizedRequestTenant(r)
	if tenantID == "" {
		writeKYCError(w, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}

	var userID string
	var frontFileID, backFileID, selfieFileID *string
	err := s.pool.QueryRow(r.Context(), `
		SELECT user_id, front_file_id, back_file_id, selfie_file_id
		FROM `+s.authSchema+`.kyc_records
		WHERE id = $1 AND tenant_id = $2`, r.PathValue("id"), tenantID).
		Scan(&userID, &frontFileID, &backFileID, &selfieFileID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeKYCError(w, http.StatusNotFound, "KYC_FILE_NOT_FOUND", "kyc file not found")
		return
	}
	if err != nil {
		writeKYCError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load kyc record")
		return
	}

	var fileID *string
	switch kind {
	case "front":
		fileID = frontFileID
	case "back":
		fileID = backFileID
	case "selfie":
		fileID = selfieFileID
	}
	if fileID == nil || *fileID == "" {
		writeKYCError(w, http.StatusNotFound, "KYC_FILE_NOT_FOUND", "kyc file not found")
		return
	}

	var size int64
	err = s.pool.QueryRow(r.Context(), `
		SELECT bytes FROM `+s.authSchema+`.kyc_files
		WHERE id = $1 AND tenant_id = $2 AND user_id = $3 AND kind = $4 AND status = 1`,
		*fileID, tenantID, userID, kind).Scan(&size)
	if errors.Is(err, pgx.ErrNoRows) {
		writeKYCError(w, http.StatusNotFound, "KYC_FILE_NOT_FOUND", "kyc file not found")
		return
	}
	if err != nil {
		writeKYCError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load kyc file")
		return
	}

	setAuditEvent(r, auditEvent{
		Action: "kyc_file_download", ResourceID: *fileID, Kind: kind, Bytes: size,
	})
	reader, mime, err := opener.OpenKYCDocument(r.Context(), tenantID, userID, *fileID)
	if errors.Is(err, auth.ErrKYCDocumentNotFound) || errors.Is(err, fs.ErrNotExist) {
		writeKYCError(w, http.StatusNotFound, "KYC_FILE_NOT_FOUND", "kyc file not found")
		return
	}
	if errors.Is(err, auth.ErrKYCFileNotConfigured) {
		writeKYCError(w, http.StatusServiceUnavailable, "KYC_FILE_NOT_CONFIGURED", "kyc file storage is not configured")
		return
	}
	if err != nil {
		writeKYCError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to open kyc file")
		return
	}
	defer reader.Close()

	w.Header().Set("Content-Type", mime)
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, reader); err != nil {
		slog.Error("copy admin kyc document", "error", err, "path", r.URL.Path)
	}
}
