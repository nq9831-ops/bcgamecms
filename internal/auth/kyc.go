package auth

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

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
		INSERT INTO kyc_doc_registry (doc_no_hash, first_tenant_id)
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
			INSERT INTO kyc_records
				(id, tenant_id, user_id, level, doc_type, doc_no_enc, doc_no_hash, cross_tenant_hit, name_enc, doc_no_cipher, name_cipher, status)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 1)`,
			id, tenantID, userID, level, docType, docHash, docHash, crossTenantHit, nameHash, docCipher, nameCipher); err != nil {
			return "", fmt.Errorf("auth: kyc record: %w", err)
		}
	} else {
		if _, err := tx.Exec(ctx, `
			INSERT INTO kyc_records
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
		SELECT status FROM kyc_records WHERE user_id = $1 ORDER BY created_at DESC LIMIT 1`,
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
		UPDATE kyc_records SET status = 2, reviewer_id = $2, reviewed_at = now()
		WHERE id = $1 AND status = 1`, recordID, reviewerID)
	if err != nil {
		if isUniqueViolation(err) {
			return errors.New("auth: duplicate approved document")
		}
		return fmt.Errorf("auth: approve kyc: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errors.New("auth: kyc record not in pending status")
	}
	if err := insertKYCReviewLog(ctx, tx, recordID, reviewerID, "APPROVE", nil); err != nil {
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
		UPDATE kyc_records SET status = 3, reject_code = $3, reviewer_id = $2, reviewed_at = now()
		WHERE id = $1 AND status = 1`, recordID, reviewerID, rejectCode)
	if err != nil {
		return fmt.Errorf("auth: reject kyc: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errors.New("auth: kyc record not in pending status")
	}
	if err := insertKYCReviewLog(ctx, tx, recordID, reviewerID, "REJECT", &rejectCode); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("auth: commit: %w", err)
	}
	return nil
}

func insertKYCReviewLog(ctx context.Context, tx pgx.Tx, recordID, reviewerID, action string, rejectCode *string) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO kyc_review_logs (record_id, reviewer_id, action, reject_code)
		VALUES ($1, $2, $3, $4)`,
		recordID, reviewerID, action, rejectCode); err != nil {
		return fmt.Errorf("auth: kyc review log: %w", err)
	}
	return nil
}
