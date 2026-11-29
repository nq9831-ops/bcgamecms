package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	// KYCIndexVersionSHA256 identifies historical unkeyed SHA-256 indexes.
	KYCIndexVersionSHA256 = 1
	// KYCIndexVersionHMAC identifies keyed HMAC-SHA256 indexes.
	KYCIndexVersionHMAC = 2
)

// ParseKYCIndexKey parses KYC_INDEX_KEY. The accepted formats are a padded
// standard-base64 encoding of exactly 32 bytes or exactly 64 hexadecimal
// characters. An empty value returns no key so non-production startup can
// remain usable for non-KYC endpoints; KYC submission still fails closed.
func ParseKYCIndexKey(raw string) ([]byte, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var (
		key []byte
		err error
	)
	if len(raw) == sha256.Size*2 {
		key, err = hex.DecodeString(raw)
	} else {
		key, err = base64.StdEncoding.DecodeString(raw)
	}
	if err != nil || len(key) != sha256.Size {
		return nil, fmt.Errorf("%w: KYC_INDEX_KEY must be 32 bytes as standard base64 or 64 hex characters", ErrKYCIndexKeyInvalid)
	}
	return key, nil
}

// KYCIndexHash computes the versioned blind index used for new KYC records.
func KYCIndexHash(key []byte, value string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(value))
	return mac.Sum(nil)
}

// WithKYCIndexKey returns a service copy using an independent HMAC key for KYC
// blind indexes. The key is copied so callers cannot mutate it concurrently.
func (s *Service) WithKYCIndexKey(key []byte) *Service {
	configured := *s
	configured.store = s.store.WithKYCIndexKey(key)
	return &configured
}

// EnsureKYCIndexKey verifies the configured key against the fingerprint stored
// in the database. The first caller initializes the fingerprint; later callers
// with different keys fail closed.
func (s *Service) EnsureKYCIndexKey(ctx context.Context) error {
	if len(s.store.kycIndexKey) != sha256.Size {
		return ErrKYCIndexKeyMissing
	}
	return ensureKYCIndexKey(ctx, s.store.pool, s.store.table("kyc_index_state"), s.store.kycIndexKey)
}

type kycIndexQuerier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func ensureKYCIndexKey(ctx context.Context, db kycIndexQuerier, table string, key []byte) error {
	fingerprint := KYCIndexHash(key, "bcgame.kyc-index-key.v1")
	tag, err := db.Exec(ctx, `INSERT INTO `+table+` (id, key_fingerprint) VALUES (1, $1) ON CONFLICT DO NOTHING`, fingerprint)
	if err != nil {
		return fmt.Errorf("auth: initialize kyc index key: %w", err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	var stored []byte
	if err := db.QueryRow(ctx, `SELECT key_fingerprint FROM `+table+` WHERE id=1`).Scan(&stored); err != nil {
		return fmt.Errorf("auth: read kyc index key: %w", err)
	}
	if !hmac.Equal(stored, fingerprint) {
		return ErrKYCIndexKeyMismatch
	}
	return nil
}

// MigrateKYCIndexHashes converts a batch of encrypted version-1 KYC records to
// version-2 HMAC indexes. Pending hash-only legacy records cannot be converted
// without plaintext, so their presence aborts the migration and they cannot be
// approved until an operator re-collects the document.
func (s *Service) MigrateKYCIndexHashes(ctx context.Context, limit int) (int, error) {
	if len(s.store.kycIndexKey) != sha256.Size {
		return 0, ErrKYCIndexKeyMissing
	}
	if s.keys == nil {
		return 0, ErrKeyringMissing
	}
	if limit <= 0 {
		return 0, fmt.Errorf("auth: kyc index migration limit must be positive")
	}

	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("auth: begin kyc index migration: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := ensureKYCIndexKey(ctx, tx, s.store.table("kyc_index_state"), s.store.kycIndexKey); err != nil {
		return 0, err
	}

	// Hash-only records that are already approved remain protected by the
	// legacy-hash submission check; rejected/expired rows cannot be approved.
	// Only pending hash-only records require operator intervention.
	var hashOnly int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM `+s.store.table("kyc_records")+`
		WHERE doc_no_hash_version = $1 AND status = 1 AND doc_no_cipher IS NULL`, KYCIndexVersionSHA256).Scan(&hashOnly); err != nil {
		return 0, fmt.Errorf("auth: inspect legacy kyc indexes: %w", err)
	}
	if hashOnly > 0 {
		return 0, fmt.Errorf("%w: %d legacy record(s) have no ciphertext", ErrKYCIndexMigrationRequired, hashOnly)
	}

	rows, err := tx.Query(ctx, `
		SELECT id, tenant_id, doc_no_hash, doc_no_cipher
		FROM `+s.store.table("kyc_records")+`
		WHERE doc_no_hash_version = $1
		ORDER BY created_at, id
		LIMIT $2
		FOR UPDATE SKIP LOCKED`, KYCIndexVersionSHA256, limit)
	if err != nil {
		return 0, fmt.Errorf("auth: select legacy kyc indexes: %w", err)
	}
	type legacyRecord struct {
		id       string
		tenantID string
		oldHash  []byte
		cipher   string
	}
	var records []legacyRecord
	for rows.Next() {
		var record legacyRecord
		if err := rows.Scan(&record.id, &record.tenantID, &record.oldHash, &record.cipher); err != nil {
			rows.Close()
			return 0, fmt.Errorf("auth: scan legacy kyc index: %w", err)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("auth: iterate legacy kyc indexes: %w", err)
	}
	rows.Close()

	now := time.Now().UTC()
	for _, record := range records {
		docNo, err := s.keys.DecryptString(record.cipher)
		if err != nil {
			return 0, fmt.Errorf("auth: decrypt legacy kyc document: %w", err)
		}
		newHash := KYCIndexHash(s.store.kycIndexKey, docNo)
		if _, err := tx.Exec(ctx, `
			UPDATE `+s.store.table("kyc_records")+`
			SET doc_no_hash = $2, doc_no_enc = $2, doc_no_hash_version = $3
			WHERE id = $1 AND doc_no_hash_version = $4`,
			record.id, newHash, KYCIndexVersionHMAC, KYCIndexVersionSHA256); err != nil {
			return 0, fmt.Errorf("auth: update legacy kyc index: %w", err)
		}

		firstTenant := record.tenantID
		firstSeen, lastSeen := now, now
		err = tx.QueryRow(ctx, `
			SELECT first_tenant_id, first_seen_at, last_seen_at
			FROM `+s.store.table("kyc_doc_registry")+`
			WHERE doc_no_hash_version = $1 AND doc_no_hash = $2`,
			KYCIndexVersionSHA256, record.oldHash).Scan(&firstTenant, &firstSeen, &lastSeen)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return 0, fmt.Errorf("auth: read legacy kyc registry: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO `+s.store.table("kyc_doc_registry")+`
				(doc_no_hash, first_tenant_id, first_seen_at, last_seen_at, doc_no_hash_version)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (doc_no_hash_version, doc_no_hash) DO UPDATE
			SET last_seen_at = GREATEST(`+s.store.table("kyc_doc_registry")+`.last_seen_at, EXCLUDED.last_seen_at)`,
			newHash, firstTenant, firstSeen, lastSeen, KYCIndexVersionHMAC); err != nil {
			return 0, fmt.Errorf("auth: migrate kyc registry: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("auth: commit kyc index migration: %w", err)
	}
	return len(records), nil
}
