package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"bcgame/internal/auth"

	"github.com/jackc/pgx/v5"
)

type kycItem struct {
	ID             string    `json:"id"`
	UserID         string    `json:"user_id"`
	DocType        string    `json:"doc_type"`
	Level          int16     `json:"level"`
	Status         int16     `json:"status"`
	CrossTenantHit bool      `json:"cross_tenant_hit"`
	CreatedAt      time.Time `json:"created_at"`
}

type kycReviewResponse struct {
	ID             string `json:"id"`
	Status         int16  `json:"status"`
	CrossTenantHit bool   `json:"cross_tenant_hit"`
}

type kycErrorResponse struct {
	Error kycError `json:"error"`
}

type kycError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// RegisterKYCRoutes mounts the tenant-scoped KYC queue and review endpoints.
func (s *Store) RegisterKYCRoutes(authStore *auth.Store) func(*http.ServeMux) {
	return func(mux *http.ServeMux) {
		mux.HandleFunc("GET /v1/admin/kyc", func(w http.ResponseWriter, r *http.Request) {
			s.handleKYCList(w, r, authStore)
		})
		mux.HandleFunc("POST /v1/admin/kyc/{id}/approve", func(w http.ResponseWriter, r *http.Request) {
			s.handleKYCApprove(w, r, authStore)
		})
		mux.HandleFunc("POST /v1/admin/kyc/{id}/reject", func(w http.ResponseWriter, r *http.Request) {
			s.handleKYCReject(w, r, authStore)
		})
		mux.HandleFunc("GET /v1/admin/kyc/{id}/files/{kind}", func(w http.ResponseWriter, r *http.Request) {
			s.handleKYCFile(w, r, authStore)
		})
	}
}

func (s *Store) handleKYCFile(w http.ResponseWriter, r *http.Request, authStore *auth.Store) {
	tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	kind := strings.TrimSpace(r.PathValue("kind"))
	if tenantID == "" {
		writeAdminError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	switch kind {
	case "front", "back", "selfie":
	default:
		writeAdminError(w, r, http.StatusBadRequest, "INVALID_KIND", "kind must be front, back or selfie")
		return
	}
	var userID string
	var fileID sql.NullString
	var size sql.NullInt64
	err := s.pool.QueryRow(r.Context(), `
		SELECT record.user_id, file.id, file.bytes
		FROM `+s.authSchema+`.kyc_records record
		LEFT JOIN `+s.authSchema+`.kyc_files file ON file.id = CASE $3
			WHEN 'front' THEN record.front_file_id
			WHEN 'back' THEN record.back_file_id
			WHEN 'selfie' THEN record.selfie_file_id END
		WHERE record.id = $1 AND record.tenant_id = $2`, r.PathValue("id"), tenantID, kind).
		Scan(&userID, &fileID, &size)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (!fileID.Valid || !size.Valid)) {
		writeAdminError(w, r, http.StatusNotFound, "KYC_FILE_NOT_FOUND", "kyc document not found")
		return
	}
	if err != nil {
		writeAdminError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load kyc document")
		return
	}
	reader, mime, err := authStore.OpenKYCDocument(r.Context(), tenantID, userID, fileID.String)
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrKYCFileNotConfigured):
			writeAdminError(w, r, http.StatusServiceUnavailable, "KYC_STORAGE_UNAVAILABLE", "kyc file storage is not configured")
		case errors.Is(err, auth.ErrKYCDocumentNotFound):
			writeAdminError(w, r, http.StatusNotFound, "KYC_FILE_NOT_FOUND", "kyc document not found")
		default:
			writeAdminError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to open kyc document")
		}
		return
	}
	defer reader.Close()
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Content-Length", strconv.Itoa(int(size.Int64)))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	setAuditEvent(r, auditEvent{
		Action: "kyc_file_download", ResourceID: r.PathValue("id"), Kind: kind, Bytes: size.Int64,
	})
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, reader)
}

func (s *Store) handleKYCList(w http.ResponseWriter, r *http.Request, authStore *auth.Store) {
	query := r.URL.Query()
	tenantID := strings.TrimSpace(query.Get("tenant_id"))
	if tenantID == "" {
		writeKYCError(w, http.StatusBadRequest, "INVALID_REQUEST", "tenant_id is required")
		return
	}
	limit := 50
	if raw := query.Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 200 {
			writeKYCError(w, http.StatusBadRequest, "INVALID_REQUEST", "limit must be 1..200")
			return
		}
		limit = parsed
	}
	var status int16
	if raw := query.Get("status"); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 16)
		if err != nil || parsed < 1 || parsed > 4 {
			writeKYCError(w, http.StatusBadRequest, "INVALID_REQUEST", "status must be 1..4")
			return
		}
		status = int16(parsed)
	}
	records, err := authStore.ListKYC(r.Context(), tenantID, status, query.Get("cursor"), limit)
	if err != nil {
		if errors.Is(err, auth.ErrInvalidKYCCursor) {
			writeKYCError(w, http.StatusBadRequest, "INVALID_CURSOR", "cursor is invalid")
		} else {
			writeKYCError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list kyc records")
		}
		return
	}
	items := make([]kycItem, len(records))
	for i, record := range records {
		items[i] = kycItem{
			ID: record.ID, UserID: record.UserID, DocType: record.DocType,
			Level: record.Level, Status: record.Status, CrossTenantHit: record.CrossTenantHit,
			CreatedAt: record.CreatedAt,
		}
	}
	next := ""
	if len(items) == limit {
		last := items[len(items)-1]
		hasMore, err := s.kycHasMore(r.Context(), tenantID, status, last)
		if err != nil {
			writeKYCError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to query kyc page")
			return
		}
		if hasMore {
			next, err = encodeCursor(last.CreatedAt, last.ID)
			if err != nil {
				writeKYCError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to encode cursor")
				return
			}
		}
	}
	writeList(w, items, next)
}

func (s *Store) kycHasMore(ctx context.Context, tenantID string, status int16, last kycItem) (bool, error) {
	query := `SELECT EXISTS (SELECT 1 FROM ` + s.authSchema + `.kyc_records WHERE tenant_id = $1`
	args := []any{tenantID}
	if status != 0 {
		args = append(args, status)
		query += ` AND status = $2`
	}
	args = append(args, last.CreatedAt, last.ID)
	query += fmt.Sprintf(` AND (created_at < $%d OR (created_at = $%d AND id < $%d)))`, len(args)-1, len(args)-1, len(args))
	var exists bool
	if err := s.pool.QueryRow(ctx, query, args...).Scan(&exists); err != nil {
		return false, fmt.Errorf("admin: query kyc page: %w", err)
	}
	return exists, nil
}

func (s *Store) handleKYCApprove(w http.ResponseWriter, r *http.Request, authStore *auth.Store) {
	recordID := r.PathValue("id")
	recordTenantID, hit, found, err := s.kycRecordOwnership(r.Context(), recordID)
	if err != nil {
		writeKYCError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load kyc record")
		return
	}
	requestedTenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if !found || requestedTenantID != "" && requestedTenantID != recordTenantID {
		writeKYCError(w, http.StatusNotFound, "KYC_NOT_FOUND", "kyc record not found")
		return
	}
	setKYCCrossTenantAudit(r, hit)
	if err := auth.NewService(authStore).ApproveKYC(r.Context(), recordID, adminActor(r)); err != nil {
		writeKYCReviewError(w, err)
		return
	}
	writeKYCReviewResponse(w, recordID, 2, hit)
}

func (s *Store) handleKYCReject(w http.ResponseWriter, r *http.Request, authStore *auth.Store) {
	recordID := r.PathValue("id")
	var request struct {
		Code string `json:"code"`
		Note string `json:"note"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeKYCError(w, http.StatusBadRequest, "INVALID_REQUEST", "body must be a JSON object")
		return
	}
	if strings.TrimSpace(request.Code) == "" {
		writeKYCError(w, http.StatusBadRequest, "INVALID_REQUEST", "code is required")
		return
	}
	recordTenantID, hit, found, err := s.kycRecordOwnership(r.Context(), recordID)
	if err != nil {
		writeKYCError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load kyc record")
		return
	}
	requestedTenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if !found || requestedTenantID != "" && requestedTenantID != recordTenantID {
		writeKYCError(w, http.StatusNotFound, "KYC_NOT_FOUND", "kyc record not found")
		return
	}
	setKYCCrossTenantAudit(r, hit)
	if err := auth.NewService(authStore).RejectKYC(r.Context(), recordID, adminActor(r), strings.TrimSpace(request.Code)); err != nil {
		writeKYCReviewError(w, err)
		return
	}
	writeKYCReviewResponse(w, recordID, 3, hit)
}

func (s *Store) kycRecordOwnership(ctx context.Context, recordID string) (tenantID string, hit, found bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT tenant_id, cross_tenant_hit FROM `+s.authSchema+`.kyc_records WHERE id = $1`, recordID).Scan(&tenantID, &hit)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, false, nil
	}
	if err != nil {
		return "", false, false, fmt.Errorf("admin: get kyc record: %w", err)
	}
	return tenantID, hit, true, nil
}

func writeKYCReviewError(w http.ResponseWriter, err error) {
	if errors.Is(err, auth.ErrKYCNotPending) || errors.Is(err, auth.ErrKYCDuplicateApproved) {
		writeKYCError(w, http.StatusConflict, "KYC_REVIEW_CONFLICT", "kyc record cannot be reviewed")
		return
	}
	writeKYCError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to review kyc record")
}

func writeKYCReviewResponse(w http.ResponseWriter, recordID string, status int16, crossTenantHit bool) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(kycReviewResponse{ID: recordID, Status: status, CrossTenantHit: crossTenantHit})
}

func writeKYCError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(kycErrorResponse{Error: kycError{Code: code, Message: message}})
}

type kycCrossTenantHitContextKey struct{}

func setKYCCrossTenantAudit(r *http.Request, hit bool) {
	*r = *r.WithContext(context.WithValue(r.Context(), kycCrossTenantHitContextKey{}, hit))
}

func adminActor(r *http.Request) string {
	if actor, ok := r.Context().Value(actorContextKey{}).(string); ok && actor != "" {
		return actor
	}
	return "admin"
}
