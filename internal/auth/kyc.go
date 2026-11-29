package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"
)

// sha256Hex returns the raw SHA-256 digest (no pepper) used for equality and
// cross-tenant matching. PII is never stored in plaintext: M1 stores only
// this hash in place of field-level encryption (04 号文档密钥体系未接入).
func sha256Hex(s string) []byte {
	h := sha256.Sum256([]byte(s))
	return h[:]
}

// SubmitKYC writes the global registry first (to detect cross-tenant reuse),
// then the per-user record as status=1 (pending). The one-identity-per-doc
// invariant is enforced by the unique index on (tenant_id, doc_no_hash)
// WHERE status=2; cross-tenant reuse is flagged, not blocked (ADR-004).
// With a keyring configured, the document number and name are also stored as
// cryptox ciphertext; the hash columns stay for equality and uniqueness.
func (s *Service) SubmitKYC(ctx context.Context, tenantID, userID string, level int16, docType, docNo, name string) (string, error) {
	docHash := sha256Hex(docNo)
	nameHash := sha256Hex(name)

	var docCipher, nameCipher any
	if s.keys != nil {
		enc, err := s.keys.EncryptString(docNo)
		if err != nil {
			return "", fmt.Errorf("auth: encrypt doc no: %w", err)
		}
		docCipher = enc
		if enc, err = s.keys.EncryptString(name); err != nil {
			return "", fmt.Errorf("auth: encrypt name: %w", err)
		}
		nameCipher = enc
	}

	id := ulid.Make().String()
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("auth: begin: %w", err)
	}
	defer tx.Rollback(ctx)

	var firstTenant string
	if err := tx.QueryRow(ctx, `
		INSERT INTO `+s.store.table("kyc_doc_registry")+` (doc_no_hash, first_tenant_id)
		VALUES ($1, $2)
		ON CONFLICT (doc_no_hash) DO UPDATE SET last_seen_at = now()
		RETURNING first_tenant_id`,
		docHash, tenantID).Scan(&firstTenant); err != nil {
		return "", fmt.Errorf("auth: registry: %w", err)
	}
	crossTenantHit := firstTenant != tenantID

	// Two statement variants keep pre-003 schemas (cmd/auth tests) working:
	// the cipher columns only exist after 003_security.sql.
	if s.keys != nil {
		if _, err := tx.Exec(ctx, `
			INSERT INTO `+s.store.table("kyc_records")+`
				(id, tenant_id, user_id, level, doc_type, doc_no_enc, doc_no_hash, cross_tenant_hit, name_enc, doc_no_cipher, name_cipher, status)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 1)`,
			id, tenantID, userID, level, docType, docHash, docHash, crossTenantHit, nameHash, docCipher, nameCipher); err != nil {
			return "", fmt.Errorf("auth: kyc record: %w", err)
		}
	} else {
		if _, err := tx.Exec(ctx, `
			INSERT INTO `+s.store.table("kyc_records")+`
				(id, tenant_id, user_id, level, doc_type, doc_no_enc, doc_no_hash, cross_tenant_hit, name_enc, status)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 1)`,
			id, tenantID, userID, level, docType, docHash, docHash, crossTenantHit, nameHash); err != nil {
			return "", fmt.Errorf("auth: kyc record: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("auth: commit: %w", err)
	}
	return id, nil
}

// GetKYCStatus returns the latest KYC record status for a user, or 0 when the
// user has never submitted KYC.
func (s *Service) GetKYCStatus(ctx context.Context, userID string) (int16, error) {
	var status int16
	err := s.store.pool.QueryRow(ctx, `
		SELECT status FROM `+s.store.table("kyc_records")+` WHERE user_id = $1 ORDER BY created_at DESC LIMIT 1`,
		userID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("auth: kyc status: %w", err)
	}
	return status, nil
}

// ApproveKYC transitions a pending KYC record to status=2 (通过) and appends an
// audit row. The one-identity-per-doc invariant is enforced by the unique
// index on (tenant_id, doc_no_hash) WHERE status=2: approving a second record
// with the same document fails with a duplicate-key violation.
func (s *Service) ApproveKYC(ctx context.Context, recordID, reviewerID string) error {
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("auth: begin: %w", err)
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `
		UPDATE `+s.store.table("kyc_records")+` SET status = 2, reviewer_id = $2, reviewed_at = now()
		WHERE id = $1 AND status = 1`, recordID, reviewerID)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrKYCDuplicateApproved
		}
		return fmt.Errorf("auth: approve kyc: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrKYCNotPending
	}
	if err := insertKYCReviewLog(ctx, tx, s.store.table("kyc_review_logs"), recordID, reviewerID, "APPROVE", nil); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("auth: commit: %w", err)
	}
	return nil
}

// RejectKYC transitions a pending KYC record to status=3 (拒绝) with a reason
// and appends an audit row.
func (s *Service) RejectKYC(ctx context.Context, recordID, reviewerID, rejectCode string) error {
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("auth: begin: %w", err)
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `
		UPDATE `+s.store.table("kyc_records")+` SET status = 3, reject_code = $3, reviewer_id = $2, reviewed_at = now()
		WHERE id = $1 AND status = 1`, recordID, reviewerID, rejectCode)
	if err != nil {
		return fmt.Errorf("auth: reject kyc: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrKYCNotPending
	}
	if err := insertKYCReviewLog(ctx, tx, s.store.table("kyc_review_logs"), recordID, reviewerID, "REJECT", &rejectCode); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("auth: commit: %w", err)
	}
	return nil
}

func insertKYCReviewLog(ctx context.Context, tx pgx.Tx, table, recordID, reviewerID, action string, rejectCode *string) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO `+table+` (record_id, reviewer_id, action, reject_code)
		VALUES ($1, $2, $3, $4)`,
		recordID, reviewerID, action, rejectCode); err != nil {
		return fmt.Errorf("auth: kyc review log: %w", err)
	}
	return nil
}

// KYCRecordDetail is the tenant-scoped KYC view returned to the account owner.
type KYCRecordDetail struct {
	ID                  string
	Level               int16
	Status              int16
	RejectCode          *string
	FrontFileID         *string
	BackFileID          *string
	SelfieFileID        *string
	CrossTenantHit      bool
	CreatedAt           time.Time
	ReviewedAt          *time.Time
	LivenessNeedsManual bool
	LivenessProvider    *string
}

// KYCPendingItem is one administrative KYC queue row.
type KYCPendingItem struct {
	ID             string
	UserID         string
	DocType        string
	Level          int16
	Status         int16
	CrossTenantHit bool
	CreatedAt      time.Time
}

// ListKYC lists a tenant's KYC records newest first with a (created_at,id) cursor.
func (s *Store) ListKYC(ctx context.Context, tenantID string, status int16, cursor string, limit int) ([]KYCPendingItem, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	query := `SELECT id, user_id, doc_type, level, status, cross_tenant_hit, created_at FROM ` + s.table("kyc_records") + ` WHERE tenant_id = $1`
	args := []any{tenantID}
	if status != 0 {
		args = append(args, status)
		query += ` AND status = $2`
	}
	if cursor != "" {
		createdAt, id, err := decodeKYCCursor(cursor)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidKYCCursor, err)
		}
		args = append(args, createdAt, id)
		query += fmt.Sprintf(` AND (created_at < $%d OR (created_at = $%d AND id < $%d))`, len(args)-1, len(args)-1, len(args))
	}
	args = append(args, limit)
	query += fmt.Sprintf(` ORDER BY created_at DESC, id DESC LIMIT $%d`, len(args))
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("auth: list kyc: %w", err)
	}
	defer rows.Close()
	items := make([]KYCPendingItem, 0)
	for rows.Next() {
		var item KYCPendingItem
		if err := rows.Scan(&item.ID, &item.UserID, &item.DocType, &item.Level, &item.Status, &item.CrossTenantHit, &item.CreatedAt); err != nil {
			return nil, fmt.Errorf("auth: scan kyc: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("auth: iterate kyc: %w", err)
	}
	return items, nil
}

func decodeKYCCursor(raw string) (time.Time, string, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		decoded, err = base64.URLEncoding.DecodeString(raw)
		if err != nil {
			return time.Time{}, "", err
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(decoded))
	decoder.DisallowUnknownFields()
	var payload struct {
		CreatedAt time.Time `json:"created_at"`
		ID        string    `json:"id"`
	}
	if err := decoder.Decode(&payload); err != nil {
		return time.Time{}, "", err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return time.Time{}, "", fmt.Errorf("trailing cursor data")
	}
	if payload.CreatedAt.IsZero() || strings.TrimSpace(payload.ID) == "" {
		return time.Time{}, "", fmt.Errorf("incomplete cursor")
	}
	return payload.CreatedAt, payload.ID, nil
}
