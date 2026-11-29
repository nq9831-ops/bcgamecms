package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/oklog/ulid/v2"
)

const (
	maxKYCDocumentBytes         = 5 << 20
	kycFileGCAdvisoryLock int64 = 0x4b594346494c45
)

// acquireKYCOperation keeps waiting saves and GC scans out of the connection
// pool. The channel is shared by Store copies; the advisory lock below still
// coordinates independently constructed Store instances.
func (s *Store) acquireKYCOperation(ctx context.Context) error {
	select {
	case <-s.fileOpGate:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// SaveKYCDocument validates and stores a KYC image under a hash-only filename.
func (s *Store) SaveKYCDocument(ctx context.Context, tenantID, userID, kind string, r io.Reader, mime string) (fileID string, err error) {
	if s.fileStore == nil {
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
	if err := validateKYCDocument(data, mime); err != nil {
		return "", err
	}

	if err := s.acquireKYCOperation(ctx); err != nil {
		return "", fmt.Errorf("auth: wait for kyc file operation: %w", err)
	}
	defer func() { s.fileOpGate <- struct{}{} }()

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("auth: begin: %w", err)
	}
	defer tx.Rollback(ctx)
	// Serialize file publication with GC across all instances sharing the DB.
	// A failed metadata write may leave an orphan, which GC can collect later.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, kycFileGCAdvisoryLock); err != nil {
		return "", fmt.Errorf("auth: lock kyc file publication: %w", err)
	}
	path, err := s.fileStore.Save(ctx, tenantID, userID, kind, data, mime)
	if err != nil {
		return "", fmt.Errorf("auth: save kyc file: %w", err)
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	fileID = ulid.Make().String()
	if err := lockKYCUser(ctx, tx, s, tenantID, userID); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE `+s.table("kyc_files")+` SET status = 0
		WHERE tenant_id = $1 AND user_id = $2 AND kind = $3 AND status = 1`,
		tenantID, userID, kind); err != nil {
		return "", fmt.Errorf("auth: replace kyc document: %w", err)
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO `+s.table("kyc_files")+` (id, tenant_id, user_id, kind, path, mime, bytes, sha256, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 1)
		ON CONFLICT (tenant_id, user_id, sha256, kind) DO UPDATE
		SET status = 1, path = EXCLUDED.path, mime = EXCLUDED.mime,
			bytes = EXCLUDED.bytes, created_at = now()
		RETURNING id`, fileID, tenantID, userID, kind, path, mime, int64(len(data)), digest).Scan(&fileID); err != nil {
		return "", fmt.Errorf("auth: save kyc document: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("auth: commit: %w", err)
	}
	return fileID, nil
}

// OpenKYCDocument opens an active file only after verifying tenant and user ownership.
func (s *Store) OpenKYCDocument(ctx context.Context, tenantID, userID, fileID string) (io.ReadCloser, string, error) {
	return s.openKYCDocument(ctx, tenantID, userID, fileID, "")
}

func (s *Store) openKYCDocument(ctx context.Context, tenantID, userID, fileID, expectedKind string) (io.ReadCloser, string, error) {
	if s.fileStore == nil {
		return nil, "", ErrKYCFileNotConfigured
	}
	query := `
		SELECT path, mime FROM ` + s.table("kyc_files") + `
		WHERE id = $1 AND tenant_id = $2 AND user_id = $3 AND status = 1`
	args := []any{fileID, tenantID, userID}
	if expectedKind != "" {
		query += ` AND kind = $4`
		args = append(args, expectedKind)
	}
	var path, mime string
	err := s.pool.QueryRow(ctx, query, args...).Scan(&path, &mime)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", ErrKYCDocumentNotFound
	}
	if err != nil {
		return nil, "", fmt.Errorf("auth: get kyc document: %w", err)
	}
	if local, ok := s.fileStore.(interface {
		normalizeStoredPath(string) (string, error)
	}); ok {
		path, err = local.normalizeStoredPath(path)
		if err != nil {
			return nil, "", fmt.Errorf("auth: open kyc document: %w", err)
		}
	}
	reader, err := s.fileStore.Open(ctx, path)
	if err != nil {
		return nil, "", fmt.Errorf("auth: open kyc document: %w", err)
	}
	return reader, mime, nil
}

// SubmitKYCWithFiles records a KYC submission after validating optional file ownership.
func (s *Store) SubmitKYCWithFiles(ctx context.Context, tenantID, userID string, level int16, docType, docNo, name, frontFileID, backFileID, selfieFileID string) (recordID string, err error) {
	if level < 1 || level > 3 {
		return "", fmt.Errorf("auth: invalid kyc level")
	}
	if len(s.kycIndexKey) != sha256.Size {
		return "", ErrKYCIndexKeyMissing
	}
	liveness, err := s.checkLiveness(ctx, tenantID, userID, selfieFileID)
	if err != nil {
		return "", err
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
	if err := ensureKYCIndexKey(ctx, tx, s.table("kyc_index_state"), s.kycIndexKey); err != nil {
		return "", err
	}
	if err := lockKYCUser(ctx, tx, s, tenantID, userID); err != nil {
		return "", err
	}
	for _, document := range []struct{ id, kind string }{
		{frontFileID, "front"}, {backFileID, "back"}, {selfieFileID, "selfie"},
	} {
		if document.id == "" {
			continue
		}
		var owned bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM `+s.table("kyc_files")+`
				WHERE id = $1 AND tenant_id = $2 AND user_id = $3 AND kind = $4 AND status = 1
			)`, document.id, tenantID, userID, document.kind).Scan(&owned); err != nil {
			return "", fmt.Errorf("auth: validate kyc document: %w", err)
		}
		if !owned {
			return "", ErrKYCDocumentNotFound
		}
	}

	docHash := KYCIndexHash(s.kycIndexKey, docNo)
	nameHash := sha256Hex(name)
	legacyDocHash := sha256Hex(docNo)
	var legacyApproved bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM `+s.table("kyc_records")+`
			WHERE tenant_id = $1 AND doc_no_hash = $2
			  AND doc_no_hash_version = $3 AND status = 2
		)`, tenantID, legacyDocHash, KYCIndexVersionSHA256).Scan(&legacyApproved); err != nil {
		return "", fmt.Errorf("auth: check legacy kyc document: %w", err)
	}
	if legacyApproved {
		return "", ErrKYCDuplicateApproved
	}

	var legacyFirstTenant *string
	if err := tx.QueryRow(ctx, `
		SELECT first_tenant_id FROM `+s.table("kyc_doc_registry")+`
		WHERE doc_no_hash_version = $1 AND doc_no_hash = $2`,
		KYCIndexVersionSHA256, legacyDocHash).Scan(&legacyFirstTenant); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("auth: legacy registry: %w", err)
	}

	var firstTenant string
	if err := tx.QueryRow(ctx, `
		INSERT INTO `+s.table("kyc_doc_registry")+` (doc_no_hash, first_tenant_id, doc_no_hash_version)
		VALUES ($1, $2, $3)
		ON CONFLICT (doc_no_hash_version, doc_no_hash) DO UPDATE SET last_seen_at = now()
		RETURNING first_tenant_id`, docHash, tenantID, KYCIndexVersionHMAC).Scan(&firstTenant); err != nil {
		return "", fmt.Errorf("auth: registry: %w", err)
	}
	crossTenantHit := firstTenant != tenantID || legacyFirstTenant != nil && *legacyFirstTenant != tenantID
	recordID = ulid.Make().String()
	if s.livenessChecker == nil {
		if _, err := tx.Exec(ctx, `
			INSERT INTO `+s.table("kyc_records")+`
				(id, tenant_id, user_id, level, doc_type, doc_no_enc, doc_no_hash,
				 cross_tenant_hit, name_enc, doc_no_cipher, name_cipher,
				 front_file_id, back_file_id, selfie_file_id, status, doc_no_hash_version)
			VALUES ($1, $2, $3, $4, $5, $6, $6, $7, $8, $9, $10, $11, $12, $13, 1, $14)`,
			recordID, tenantID, userID, level, docType, docHash, crossTenantHit,
			nameHash, docCipher, nameCipher, nullableKYCFileID(frontFileID),
			nullableKYCFileID(backFileID), nullableKYCFileID(selfieFileID), KYCIndexVersionHMAC); err != nil {
			return "", fmt.Errorf("auth: kyc record: %w", err)
		}
	} else if _, err := tx.Exec(ctx, `
		INSERT INTO `+s.table("kyc_records")+`
			(id, tenant_id, user_id, level, doc_type, doc_no_enc, doc_no_hash,
			 cross_tenant_hit, name_enc, doc_no_cipher, name_cipher,
			 front_file_id, back_file_id, selfie_file_id,
			 liveness_needs_manual, liveness_provider, liveness_score, face_match_score, status, doc_no_hash_version)
		VALUES ($1, $2, $3, $4, $5, $6, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, 1, $18)`,
		recordID, tenantID, userID, level, docType, docHash, crossTenantHit,
		nameHash, docCipher, nameCipher, nullableKYCFileID(frontFileID),
		nullableKYCFileID(backFileID), nullableKYCFileID(selfieFileID),
		liveness.NeedsManual, nullableLivenessProvider(liveness.Provider), liveness.LivenessScore, liveness.FaceMatchScore, KYCIndexVersionHMAC); err != nil {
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
			selfie_file_id, cross_tenant_hit, created_at, reviewed_at,
			liveness_needs_manual, liveness_provider
		FROM `+s.table("kyc_records")+`
		WHERE tenant_id = $1 AND user_id = $2
		ORDER BY created_at DESC, id DESC LIMIT 1`, tenantID, userID).
		Scan(&detail.ID, &detail.Level, &detail.Status, &detail.RejectCode,
			&detail.FrontFileID, &detail.BackFileID, &detail.SelfieFileID,
			&detail.CrossTenantHit, &detail.CreatedAt, &detail.ReviewedAt,
			&detail.LivenessNeedsManual, &detail.LivenessProvider)
	if isUndefinedColumn(err) {
		err = s.pool.QueryRow(ctx, `
			SELECT id, level, status, reject_code, front_file_id, back_file_id,
				selfie_file_id, cross_tenant_hit, created_at, reviewed_at
			FROM `+s.table("kyc_records")+`
			WHERE tenant_id = $1 AND user_id = $2
			ORDER BY created_at DESC, id DESC LIMIT 1`, tenantID, userID).
			Scan(&detail.ID, &detail.Level, &detail.Status, &detail.RejectCode,
				&detail.FrontFileID, &detail.BackFileID, &detail.SelfieFileID,
				&detail.CrossTenantHit, &detail.CreatedAt, &detail.ReviewedAt)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return KYCRecordDetail{}, ErrKYCRecordNotFound
	}
	if err != nil {
		return KYCRecordDetail{}, fmt.Errorf("auth: get kyc record: %w", err)
	}
	return detail, nil
}

func isUndefinedColumn(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42703"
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

func validateKYCDocument(data []byte, mime string) error {
	switch mime {
	case "image/jpeg":
		if len(data) < 3 || data[0] != 0xff || data[1] != 0xd8 || data[2] != 0xff {
			return ErrInvalidKYCDocument
		}
		if _, _, err := image.DecodeConfig(bytes.NewReader(data)); err != nil {
			return ErrInvalidKYCDocument
		}
	case "image/png":
		if len(data) < 8 || !bytes.Equal(data[:8], []byte("\x89PNG\r\n\x1a\n")) {
			return ErrInvalidKYCDocument
		}
		if _, _, err := image.DecodeConfig(bytes.NewReader(data)); err != nil {
			return ErrInvalidKYCDocument
		}
	case "image/webp":
		return validateWebP(data)
	default:
		return ErrInvalidKYCDocument
	}
	return nil
}

func validateWebP(data []byte) error {
	const headerSize = 12
	if len(data) < headerSize+8 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return ErrInvalidKYCDocument
	}
	if uint64(binary.LittleEndian.Uint32(data[4:8]))+8 != uint64(len(data)) {
		return ErrInvalidKYCDocument
	}
	chunks := 0
	for offset := headerSize; offset < len(data); {
		if len(data)-offset < 8 {
			return ErrInvalidKYCDocument
		}
		size := int(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		offset += 8
		if size > len(data)-offset {
			return ErrInvalidKYCDocument
		}
		offset += size
		if size&1 != 0 {
			if offset >= len(data) {
				return ErrInvalidKYCDocument
			}
			offset++
		}
		chunks++
	}
	if chunks == 0 {
		return ErrInvalidKYCDocument
	}
	return nil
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

func nullableLivenessProvider(provider string) any {
	if provider == "" {
		return nil
	}
	return provider
}
