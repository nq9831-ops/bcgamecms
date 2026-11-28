package gateway

import (
	"errors"
	"net/http"
	"strings"

	"bcgame/internal/api"
	"bcgame/internal/auth"
)

func (s *Server) handleGet2FA(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	enabled, err := s.authStore.Get2FAStatus(r.Context(), identity.TenantID, identity.UserID)
	if err != nil {
		s.respondError(w, r, "get 2fa status", err)
		return
	}
	api.WriteData(w, r, http.StatusOK, map[string]bool{"enabled": enabled})
}

func (s *Server) handleEnroll2FA(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	secret, uri, err := s.auth.EnrollTOTP(r.Context(), identity.TenantID, identity.UserID)
	if err != nil {
		s.respondError(w, r, "enroll 2fa", err)
		return
	}
	api.WriteData(w, r, http.StatusCreated, map[string]string{"secret": secret, "otpauth_uri": uri})
}

func (s *Server) handleActivate2FA(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	code, ok := totpCode(w, r)
	if !ok {
		return
	}
	if err := s.auth.ActivateTOTP(r.Context(), identity.UserID, code); err != nil {
		s.respondError(w, r, "activate 2fa", err)
		return
	}
	api.WriteData(w, r, http.StatusOK, map[string]bool{"enabled": true})
}

func (s *Server) handleDisable2FA(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	code, ok := totpCode(w, r)
	if !ok {
		return
	}
	if err := s.authStore.DisableTOTP(r.Context(), identity.TenantID, identity.UserID, code); err != nil {
		s.respondError(w, r, "disable 2fa", err)
		return
	}
	api.WriteData(w, r, http.StatusOK, map[string]bool{"enabled": false})
}

func totpCode(w http.ResponseWriter, r *http.Request) (string, bool) {
	var payload struct {
		Code string `json:"code"`
	}
	if err := decodeJSON(w, r, &payload); err != nil {
		writeDecodeError(w, r, err)
		return "", false
	}
	if strings.TrimSpace(payload.Code) == "" {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed, "code is required")
		return "", false
	}
	return strings.TrimSpace(payload.Code), true
}

func (s *Server) handleGetKYC(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	record, err := s.authStore.GetKYCRecord(r.Context(), identity.TenantID, identity.UserID)
	if errors.Is(err, auth.ErrKYCRecordNotFound) {
		api.WriteData(w, r, http.StatusOK, map[string]any{"status": "NONE", "level": 0})
		return
	}
	if err != nil {
		s.respondError(w, r, "get kyc", err)
		return
	}
	rejectionReason := ""
	if record.RejectCode != nil {
		rejectionReason = *record.RejectCode
	}
	api.WriteData(w, r, http.StatusOK, map[string]any{
		"id": record.ID, "level": record.Level, "status": kycStatusText(record.Status), "status_code": record.Status,
		"reject_code": record.RejectCode, "rejection_reason": rejectionReason,
		"front_file_id": record.FrontFileID, "back_file_id": record.BackFileID, "selfie_file_id": record.SelfieFileID,
		"cross_tenant_hit": record.CrossTenantHit, "created_at": record.CreatedAt.UTC(), "reviewed_at": record.ReviewedAt,
	})
}

func (s *Server) handleSubmitKYC(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	var payload struct {
		Level          int16  `json:"level"`
		DocType        string `json:"doc_type"`
		DocNo          string `json:"doc_no"`
		DocumentType   string `json:"document_type"`
		DocumentNumber string `json:"document_number"`
		Name           string `json:"name"`
		FrontFileID    string `json:"front_file_id"`
		BackFileID     string `json:"back_file_id"`
		SelfieFileID   string `json:"selfie_file_id"`
	}
	if err := decodeJSON(w, r, &payload); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	if strings.TrimSpace(payload.DocumentType) != "" {
		payload.DocType = payload.DocumentType
	}
	if strings.TrimSpace(payload.DocumentNumber) != "" {
		payload.DocNo = payload.DocumentNumber
	}
	payload.DocType = strings.TrimSpace(payload.DocType)
	payload.DocNo = strings.TrimSpace(payload.DocNo)
	payload.Name = strings.TrimSpace(payload.Name)
	if payload.Level < 1 || payload.Level > 3 || payload.DocType == "" || payload.DocNo == "" || payload.Name == "" {
		api.WriteError(w, r, http.StatusUnprocessableEntity, api.CodeValidationFailed,
			"level, document_type (doc_type), document_number (doc_no) and name are required")
		return
	}
	recordID, err := s.authStore.SubmitKYCWithFiles(r.Context(), identity.TenantID, identity.UserID,
		payload.Level, payload.DocType, payload.DocNo, payload.Name,
		payload.FrontFileID, payload.BackFileID, payload.SelfieFileID)
	if err != nil {
		s.respondError(w, r, "submit kyc", err)
		return
	}
	api.WriteData(w, r, http.StatusCreated, map[string]any{
		"record_id": recordID, "status": "PENDING", "status_code": 1, "level": payload.Level,
	})
}

func kycStatusText(status int16) string {
	switch status {
	case 1:
		return "PENDING"
	case 2:
		return "VERIFIED"
	case 3, 4:
		return "REJECTED"
	default:
		return "NONE"
	}
}

func (s *Server) handleUploadKYCDocument(w http.ResponseWriter, r *http.Request) {
	identity, _ := api.IdentityFromContext(r.Context())
	if err := r.ParseMultipartForm(maxKYCUploadBytes); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	kind := r.FormValue("kind")
	file, header, err := r.FormFile("file")
	if err != nil {
		api.WriteError(w, r, http.StatusBadRequest, api.CodeBadRequest, "kind and file are required")
		return
	}
	defer file.Close()
	if header.Size > 5<<20 {
		api.WriteError(w, r, http.StatusRequestEntityTooLarge, "KYC_FILE_TOO_LARGE", "kyc document exceeds 5 MiB")
		return
	}
	fileID, err := s.authStore.SaveKYCDocument(r.Context(), identity.TenantID, identity.UserID,
		kind, file, header.Header.Get("Content-Type"))
	if err != nil {
		s.respondError(w, r, "upload kyc document", err)
		return
	}
	api.WriteData(w, r, http.StatusCreated, map[string]string{"file_id": fileID})
}
