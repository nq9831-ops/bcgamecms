package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"
)

const maxKYCDocumentBytes = 5 << 20

// SaveKYCDocument validates and stores a KYC image under a hash-only filename.
func (s *Store) SaveKYCDocument(ctx context.Context, tenantID, userID, kind string, r io.Reader, mime string) (fileID string, err error) {
	if s.filesDir == "" {
		return "", ErrKYCFileNotConfigured
	}
	if !validKYCKind(kind) || !validKYCMime(mime) || r == nil || !validKYCPathSegment(tenantID) || !validKYCPathSegment(userID) {
		return "", ErrInvalidKYCDocument
	}
	exists, err := s.UserExists(ctx, tenantID, userID)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", ErrUserNotFound
	}
	data, err := io.ReadAll(io.LimitReader(r, maxKYCDocumentBytes+1))
	if err != nil {
		return "", fmt.Errorf("auth: read kyc document: %w", err)
	}
	if len(data) == 0 {
		return "", ErrInvalidKYCDocument
	}
	if len(data) > maxKYCDocumentBytes {
		return "", ErrKYCDocumentTooLarge
	}

	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	userDir := filepath.Join(s.filesDir, tenantID, userID)
	if err := os.MkdirAll(userDir, 0o700); err != nil {
		return "", fmt.Errorf("auth: create kyc directory: %w", err)
	}
	if err := os.Chmod(userDir, 0o700); err != nil {
		return "", fmt.Errorf("auth: secure kyc directory: %w", err)
	}
	finalPath := filepath.Join(userDir, digest)
	_, statErr := os.Stat(finalPath)
	existed := statErr == nil
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return "", fmt.Errorf("auth: stat kyc document: %w", statErr)
	}
	temporary, err := os.CreateTemp(userDir, ".kyc-*")
	if err != nil {
		return "", fmt.Errorf("auth: create kyc temporary file: %w", err)
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return "", fmt.Errorf("auth: write kyc document: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return "", fmt.Errorf("auth: close kyc document: %w", err)
	}
	if err := os.Rename(temporaryPath, finalPath); err != nil {
		return "", fmt.Errorf("auth: publish kyc document: %w", err)
	}

	fileID = ulid.Make().String()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		if !existed {
			_ = os.Remove(finalPath)
		}
		return "", fmt.Errorf("auth: begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := lockKYCUser(ctx, tx, s, tenantID, userID); err != nil {
		if !existed {
			_ = os.Remove(finalPath)
		}
		return "", err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE `+s.table("kyc_files")+` SET status = 0
		WHERE tenant_id = $1 AND user_id = $2 AND kind = $3 AND status = 1`,
		tenantID, userID, kind); err != nil {
		if !existed {
			_ = os.Remove(finalPath)
		}
		return "", fmt.Errorf("auth: replace kyc document: %w", err)
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO `+s.table("kyc_files")+` (id, tenant_id, user_id, kind, path, mime, bytes, sha256, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 1)
		ON CONFLICT (tenant_id, user_id, sha256, kind) DO UPDATE
		SET status = 1, path = EXCLUDED.path, mime = EXCLUDED.mime,
			bytes = EXCLUDED.bytes, created_at = now()
		RETURNING id`, fileID, tenantID, userID, kind, finalPath, mime, int64(len(data)), digest).Scan(&fileID); err != nil {
		if !existed {
			_ = os.Remove(finalPath)
		}
		return "", fmt.Errorf("auth: save kyc document: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		if !existed {
			_ = os.Remove(finalPath)
		}
		return "", fmt.Errorf("auth: commit: %w", err)
	}
	return fileID, nil
}

// SubmitKYCWithFiles records a KYC submission after validating optional file ownership.
func (s *Store) SubmitKYCWithFiles(ctx context.Context, tenantID, userID string, level int16, docType, docNo, name, frontFileID, backFileID, selfieFileID string) (recordID string, err error) {
	if level < 1 || level > 3 {
		return "", fmt.Errorf("auth: invalid kyc level")
	}
	var docCipher, nameCipher any
	if s.keys != nil {
		encrypted, err := s.keys.EncryptString(docNo)
		if err != nil {
			return "", fmt.Errorf("auth: encrypt doc no: %w", err)
		}
		docCipher = encrypted
		encrypted, err = s.keys.EncryptString(name)
		if err != nil {
			return "", fmt.Errorf("auth: encrypt name: %w", err)
		}
		nameCipher = encrypted
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("auth: begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := lockKYCUser(ctx, tx, s, tenantID, userID); err != nil {
		return "", err
	}
	for _, fileID := range []string{frontFileID, backFileID, selfieFileID} {
		if fileID == "" {
			continue
		}
		var owned bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM `+s.table("kyc_files")+`
				WHERE id = $1 AND tenant_id = $2 AND user_id = $3 AND status = 1
			)`, fileID, tenantID, userID).Scan(&owned); err != nil {
			return "", fmt.Errorf("auth: validate kyc document: %w", err)
		}
		if !owned {
			return "", ErrKYCDocumentNotFound
		}
	}

	docHash := sha256Hex(docNo)
	nameHash := sha256Hex(name)
	var firstTenant string
	if err := tx.QueryRow(ctx, `
		INSERT INTO `+s.table("kyc_doc_registry")+` (doc_no_hash, first_tenant_id)
		VALUES ($1, $2)
		ON CONFLICT (doc_no_hash) DO UPDATE SET last_seen_at = now()
		RETURNING first_tenant_id`, docHash, tenantID).Scan(&firstTenant); err != nil {
		return "", fmt.Errorf("auth: registry: %w", err)
	}
	recordID = ulid.Make().String()
	if _, err := tx.Exec(ctx, `
		INSERT INTO `+s.table("kyc_records")+`
			(id, tenant_id, user_id, level, doc_type, doc_no_enc, doc_no_hash,
			 cross_tenant_hit, name_enc, doc_no_cipher, name_cipher,
			 front_file_id, back_file_id, selfie_file_id, status)
		VALUES ($1, $2, $3, $4, $5, $6, $6, $7, $8, $9, $10, $11, $12, $13, 1)`,
		recordID, tenantID, userID, level, docType, docHash, firstTenant != tenantID,
		nameHash, docCipher, nameCipher, nullableKYCFileID(frontFileID),
		nullableKYCFileID(backFileID), nullableKYCFileID(selfieFileID)); err != nil {
		return "", fmt.Errorf("auth: kyc record: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("auth: commit: %w", err)
	}
	return recordID, nil
}

// GetKYCRecord returns the latest tenant-scoped KYC record for a user.
func (s *Store) GetKYCRecord(ctx context.Context, tenantID, userID string) (KYCRecordDetail, error) {
	var detail KYCRecordDetail
	err := s.pool.QueryRow(ctx, `
		SELECT id, level, status, reject_code, front_file_id, back_file_id,
			selfie_file_id, cross_tenant_hit, created_at, reviewed_at
		FROM `+s.table("kyc_records")+`
		WHERE tenant_id = $1 AND user_id = $2
		ORDER BY created_at DESC, id DESC LIMIT 1`, tenantID, userID).
		Scan(&detail.ID, &detail.Level, &detail.Status, &detail.RejectCode,
			&detail.FrontFileID, &detail.BackFileID, &detail.SelfieFileID,
			&detail.CrossTenantHit, &detail.CreatedAt, &detail.ReviewedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return KYCRecordDetail{}, ErrKYCRecordNotFound
	}
	if err != nil {
		return KYCRecordDetail{}, fmt.Errorf("auth: get kyc record: %w", err)
	}
	return detail, nil
}

func lockKYCUser(ctx context.Context, tx pgx.Tx, store *Store, tenantID, userID string) error {
	var id string
	err := tx.QueryRow(ctx, `SELECT id FROM `+store.table("users")+` WHERE id = $1 AND tenant_id = $2 FOR UPDATE`, userID, tenantID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrUserNotFound
	}
	if err != nil {
		return fmt.Errorf("auth: lock kyc user: %w", err)
	}
	return nil
}

func validKYCKind(kind string) bool {
	switch kind {
	case "front", "back", "selfie":
		return true
	default:
		return false
	}
}

func validKYCMime(mime string) bool {
	switch mime {
	case "image/jpeg", "image/png", "image/webp":
		return true
	default:
		return false
	}
}

func validKYCPathSegment(value string) bool {
	if value == "" || value == "." || value == ".." || len(value) > 128 {
		return false
	}
	for _, char := range value {
		if char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '_' || char == '-' || char == '.' {
			continue
		}
		return false
	}
	return true
}

func nullableKYCFileID(fileID string) any {
	if fileID == "" {
		return nil
	}
	return fileID
}
