package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestSetContactEncryptsPII(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")

	const phone = "+8613800138000"
	const email = "Alice@Example.com"
	if err := s.SetContact(ctx, userID, phone, email); err != nil {
		t.Fatalf("set contact: %v", err)
	}

	var phoneCipher, emailCipher string
	var phoneHash, emailHash []byte
	if err := s.store.pool.QueryRow(ctx,
		`SELECT phone_cipher, email_cipher, phone_hash, email_hash FROM users WHERE id = $1`,
		userID).Scan(&phoneCipher, &emailCipher, &phoneHash, &emailHash); err != nil {
		t.Fatalf("query users: %v", err)
	}
	if strings.Contains(phoneCipher, "13800138000") || strings.Contains(emailCipher, "Alice") {
		t.Fatal("ciphertext columns must never contain plaintext PII")
	}
	if !strings.HasPrefix(phoneCipher, "v1:") || !strings.HasPrefix(emailCipher, "v1:") {
		t.Fatalf("cipher prefixes = %q/%q, want v1:", phoneCipher[:3], emailCipher[:3])
	}
	if got, err := s.keys.DecryptString(phoneCipher); err != nil || got != phone {
		t.Fatalf("decrypt phone = %q, %v; want %q", got, err, phone)
	}
	// Email is normalized (lowercased+trimmed) before both hash and cipher so
	// equality lookups stay stable.
	if got, err := s.keys.DecryptString(emailCipher); err != nil || got != "alice@example.com" {
		t.Fatalf("decrypt email = %q, %v; want lowercased", got, err)
	}
	if string(phoneHash) != string(sha256Hex(phone)) {
		t.Fatal("phone_hash must be SHA-256 of the normalized phone for equality lookup")
	}
	if string(emailHash) != string(sha256Hex("alice@example.com")) {
		t.Fatal("email_hash must be SHA-256 of the normalized email")
	}

	gotPhone, gotEmail, err := s.GetContact(ctx, userID)
	if err != nil {
		t.Fatalf("get contact: %v", err)
	}
	if gotPhone != phone || gotEmail != "alice@example.com" {
		t.Fatalf("get contact = %q/%q, want %q/%q", gotPhone, gotEmail, phone, "alice@example.com")
	}
}

func TestSetContactDuplicatePhoneRejected(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	alice := registerUser(t, s, "t1", "alice")
	bobby := registerUser(t, s, "t1", "bobby")

	if err := s.SetContact(ctx, alice, "+8613800138000", ""); err != nil {
		t.Fatalf("set alice contact: %v", err)
	}
	if err := s.SetContact(ctx, bobby, "+8613800138000", ""); !errors.Is(err, ErrContactTaken) {
		t.Fatalf("duplicate phone error = %v, want ErrContactTaken", err)
	}
}

func TestGetContactWithoutPII(t *testing.T) {
	s := setupAuth(t)
	userID := registerUser(t, s, "t1", "alice")
	phone, email, err := s.GetContact(context.Background(), userID)
	if err != nil {
		t.Fatalf("get contact: %v", err)
	}
	if phone != "" || email != "" {
		t.Fatalf("empty contact = %q/%q, want empty strings", phone, email)
	}
}

func TestSetContactRequiresKeyring(t *testing.T) {
	s := setupAuth(t)
	userID := registerUser(t, s, "t1", "alice")
	plain := NewService(s.store)
	if err := plain.SetContact(context.Background(), userID, "+8613800138000", ""); !errors.Is(err, ErrKeyringMissing) {
		t.Fatalf("set contact without keyring error = %v, want ErrKeyringMissing", err)
	}
}

func TestSubmitKYCEncryptsDocNo(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")

	const docNo = "110101199001011234"
	const name = "Alice Zhang"
	recordID, err := s.SubmitKYC(ctx, "t1", userID, 1, "ID_CARD", docNo, name)
	if err != nil {
		t.Fatalf("submit kyc: %v", err)
	}

	var docCipher, nameCipher string
	var docHash []byte
	if err := s.store.pool.QueryRow(ctx,
		`SELECT doc_no_cipher, name_cipher, doc_no_hash FROM kyc_records WHERE id = $1`,
		recordID).Scan(&docCipher, &nameCipher, &docHash); err != nil {
		t.Fatalf("query kyc record: %v", err)
	}
	if strings.Contains(docCipher, docNo) || strings.Contains(nameCipher, name) {
		t.Fatal("kyc ciphertext columns must never contain plaintext PII")
	}
	if !strings.HasPrefix(docCipher, "v1:") || !strings.HasPrefix(nameCipher, "v1:") {
		t.Fatalf("kyc cipher prefixes = %q/%q, want v1:", docCipher[:3], nameCipher[:3])
	}
	if got, err := s.keys.DecryptString(docCipher); err != nil || got != docNo {
		t.Fatalf("decrypt doc = %q, %v", got, err)
	}
	if got, err := s.keys.DecryptString(nameCipher); err != nil || got != name {
		t.Fatalf("decrypt name = %q, %v", got, err)
	}
	// The document blind index is keyed and independent from PII encryption.
	if string(docHash) != string(KYCIndexHash(testKYCIndexKey(t), docNo)) {
		t.Fatal("doc_no_hash must be HMAC-SHA256(doc_no)")
	}

	gotDoc, gotName, err := s.RevealKYCDoc(ctx, recordID)
	if err != nil {
		t.Fatalf("reveal kyc: %v", err)
	}
	if gotDoc != docNo || gotName != name {
		t.Fatalf("reveal = %q/%q, want %q/%q", gotDoc, gotName, docNo, name)
	}
}

func TestRevealKYCDocWithoutCiphertext(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")

	// Legacy record written before field encryption (hash-only) has no cipher.
	if _, err := s.store.pool.Exec(ctx, `
		INSERT INTO kyc_records (id, tenant_id, user_id, level, doc_type, doc_no_enc, doc_no_hash, name_enc, status)
		VALUES ('kyc-legacy', 't1', $1, 1, 'ID_CARD', $2, $2, $3, 1)`,
		userID, sha256Hex("110101199001011234"), sha256Hex("Alice")); err != nil {
		t.Fatalf("seed legacy record: %v", err)
	}
	if _, _, err := s.RevealKYCDoc(ctx, "kyc-legacy"); !errors.Is(err, ErrPIIUnavailable) {
		t.Fatalf("reveal legacy record error = %v, want ErrPIIUnavailable", err)
	}
}

func TestRevealKYCDocNotFound(t *testing.T) {
	s := setupAuth(t)
	if _, _, err := s.RevealKYCDoc(context.Background(), "no-such-record"); !errors.Is(err, ErrKYCRecordNotFound) {
		t.Fatalf("reveal missing record error = %v, want ErrKYCRecordNotFound", err)
	}
}

func TestApproveKYCWritesReviewLog(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	recordID, err := s.SubmitKYC(ctx, "t1", userID, 1, "ID_CARD", "110101199001011234", "Alice")
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if err := s.ApproveKYC(ctx, recordID, "reviewer-1"); err != nil {
		t.Fatalf("approve: %v", err)
	}
	var reviewer, action string
	if err := s.store.pool.QueryRow(ctx,
		`SELECT reviewer_id, action FROM kyc_review_logs WHERE record_id = $1 ORDER BY id DESC LIMIT 1`,
		recordID).Scan(&reviewer, &action); err != nil {
		t.Fatalf("query review log: %v", err)
	}
	if reviewer != "reviewer-1" || action != "APPROVE" {
		t.Fatalf("review log = %q/%q, want reviewer-1/APPROVE", reviewer, action)
	}
}

func TestRejectKYCWritesReviewLog(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	recordID, err := s.SubmitKYC(ctx, "t1", userID, 1, "ID_CARD", "110101199001011234", "Alice")
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if err := s.RejectKYC(ctx, recordID, "reviewer-2", "WDR_KYC_MISMATCH"); err != nil {
		t.Fatalf("reject: %v", err)
	}
	var reviewer, action, code string
	if err := s.store.pool.QueryRow(ctx,
		`SELECT reviewer_id, action, reject_code FROM kyc_review_logs WHERE record_id = $1 ORDER BY id DESC LIMIT 1`,
		recordID).Scan(&reviewer, &action, &code); err != nil {
		t.Fatalf("query review log: %v", err)
	}
	if reviewer != "reviewer-2" || action != "REJECT" || code != "WDR_KYC_MISMATCH" {
		t.Fatalf("review log = %q/%q/%q, want reviewer-2/REJECT/WDR_KYC_MISMATCH", reviewer, action, code)
	}
}
