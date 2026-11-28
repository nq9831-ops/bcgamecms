package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// normalizePhone keeps the caller-provided E.164 form stable for hashing and
// encryption; formatting/normalization happens before this layer.
func normalizePhone(phone string) string {
	return strings.TrimSpace(phone)
}

// normalizeEmail lowercases and trims so lookups are case-insensitive.
func normalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// SetContact stores phone/email as cryptox ciphertext plus a SHA-256 blind
// index for equality lookups. Empty arguments leave the current value
// untouched. Plaintext never reaches SQL parameters bound for the hash or log
// paths; the ciphertext is the only PII representation at rest.
func (s *Service) SetContact(ctx context.Context, userID, phone, email string) error {
	if s.keys == nil {
		return ErrKeyringMissing
	}
	var phoneCipher, emailCipher any
	var phoneHash, emailHash []byte
	if normalized := normalizePhone(phone); normalized != "" {
		enc, err := s.keys.EncryptString(normalized)
		if err != nil {
			return fmt.Errorf("auth: encrypt phone: %w", err)
		}
		phoneCipher, phoneHash = enc, sha256Hex(normalized)
	}
	if normalized := normalizeEmail(email); normalized != "" {
		enc, err := s.keys.EncryptString(normalized)
		if err != nil {
			return fmt.Errorf("auth: encrypt email: %w", err)
		}
		emailCipher, emailHash = enc, sha256Hex(normalized)
	}
	if phoneCipher == nil && emailCipher == nil {
		return nil
	}

	tag, err := s.store.pool.Exec(ctx, `
		UPDATE users SET
			phone_cipher = COALESCE($2, phone_cipher),
			phone_hash   = COALESCE($3, phone_hash),
			email_cipher = COALESCE($4, email_cipher),
			email_hash   = COALESCE($5, email_hash),
			updated_at   = now()
		WHERE id = $1`,
		userID, phoneCipher, phoneHash, emailCipher, emailHash)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrContactTaken
		}
		return fmt.Errorf("auth: set contact: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrUserNotFound
	}
	return nil
}

// GetContact decrypts the user's phone/email on demand. Missing values come
// back as empty strings.
func (s *Service) GetContact(ctx context.Context, userID string) (phone, email string, err error) {
	if s.keys == nil {
		return "", "", ErrKeyringMissing
	}
	var phoneCipher, emailCipher *string
	err = s.store.pool.QueryRow(ctx,
		`SELECT phone_cipher, email_cipher FROM users WHERE id = $1`, userID).
		Scan(&phoneCipher, &emailCipher)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrUserNotFound
	}
	if err != nil {
		return "", "", fmt.Errorf("auth: get contact: %w", err)
	}
	if phoneCipher != nil {
		phone, err = s.keys.DecryptString(*phoneCipher)
		if err != nil {
			return "", "", fmt.Errorf("auth: decrypt phone: %w", err)
		}
	}
	if emailCipher != nil {
		email, err = s.keys.DecryptString(*emailCipher)
		if err != nil {
			return "", "", fmt.Errorf("auth: decrypt email: %w", err)
		}
	}
	return phone, email, nil
}

// MaskContact returns the account-safe phone and email representations.
func MaskContact(phone, email string) (phoneMasked, emailMasked string) {
	phoneRunes := []rune(phone)
	if len(phoneRunes) <= 5 {
		phoneMasked = strings.Repeat("*", len(phoneRunes))
	} else {
		phoneMasked = string(phoneRunes[:3]) + strings.Repeat("*", len(phoneRunes)-5) + string(phoneRunes[len(phoneRunes)-2:])
	}
	if email == "" {
		return phoneMasked, ""
	}
	if at := strings.LastIndex(email, "@"); at > 0 {
		return phoneMasked, string([]rune(email)[:1]) + "***" + email[at:]
	}
	return phoneMasked, string([]rune(email)[:1]) + "***"
}

// GetMaskedContact decrypts and masks the user's phone and email.
func (s *Store) GetMaskedContact(ctx context.Context, userID string) (phoneMasked, emailMasked string, err error) {
	if s.keys == nil {
		return "", "", ErrKeyringMissing
	}
	var phoneCipher, emailCipher *string
	err = s.pool.QueryRow(ctx, `SELECT phone_cipher, email_cipher FROM `+s.table("users")+` WHERE id = $1`, userID).
		Scan(&phoneCipher, &emailCipher)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrUserNotFound
	}
	if err != nil {
		return "", "", fmt.Errorf("auth: get masked contact: %w", err)
	}
	var phone, email string
	if phoneCipher != nil {
		phone, err = s.keys.DecryptString(*phoneCipher)
		if err != nil {
			return "", "", fmt.Errorf("auth: decrypt phone: %w", err)
		}
	}
	if emailCipher != nil {
		email, err = s.keys.DecryptString(*emailCipher)
		if err != nil {
			return "", "", fmt.Errorf("auth: decrypt email: %w", err)
		}
	}
	phoneMasked, emailMasked = MaskContact(phone, email)
	return phoneMasked, emailMasked, nil
}

// RevealKYCDoc decrypts a KYC record's document number and name for
// compliance roles. Records submitted before field encryption (hash-only)
// return ErrPIIUnavailable; plaintext is not reconstructable.
func (s *Service) RevealKYCDoc(ctx context.Context, recordID string) (docNo, name string, err error) {
	if s.keys == nil {
		return "", "", ErrKeyringMissing
	}
	var docCipher, nameCipher *string
	err = s.store.pool.QueryRow(ctx,
		`SELECT doc_no_cipher, name_cipher FROM kyc_records WHERE id = $1`, recordID).
		Scan(&docCipher, &nameCipher)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrKYCRecordNotFound
	}
	if err != nil {
		return "", "", fmt.Errorf("auth: reveal kyc: %w", err)
	}
	if docCipher == nil || nameCipher == nil {
		return "", "", ErrPIIUnavailable
	}
	docNo, err = s.keys.DecryptString(*docCipher)
	if err != nil {
		return "", "", fmt.Errorf("auth: decrypt doc no: %w", err)
	}
	name, err = s.keys.DecryptString(*nameCipher)
	if err != nil {
		return "", "", fmt.Errorf("auth: decrypt name: %w", err)
	}
	return docNo, name, nil
}
