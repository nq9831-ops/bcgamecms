package auth

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"testing"
)

func testKYCIndexKey(t *testing.T) []byte {
	t.Helper()
	return bytes.Repeat([]byte{0x5a}, 32)
}

func TestParseKYCIndexKey(t *testing.T) {
	key := testKYCIndexKey(t)
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{name: "base64", raw: base64.StdEncoding.EncodeToString(key)},
		{name: "hex", raw: hex.EncodeToString(key)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseKYCIndexKey(tc.raw)
			if err != nil {
				t.Fatalf("ParseKYCIndexKey() error = %v", err)
			}
			if !bytes.Equal(got, key) {
				t.Fatalf("ParseKYCIndexKey() = %x, want %x", got, key)
			}
		})
	}
}

func TestParseKYCIndexKeyRejectsInvalidValues(t *testing.T) {
	for _, raw := range []string{
		"not-base64-or-hex",
		base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x5a}, 31)),
		base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x5a}, 33)),
		"zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz",
	} {
		if _, err := ParseKYCIndexKey(raw); !errors.Is(err, ErrKYCIndexKeyInvalid) {
			t.Fatalf("ParseKYCIndexKey(%q) error = %v, want ErrKYCIndexKeyInvalid", raw, err)
		}
	}
}

func TestSubmitKYCUsesHMACBlindIndex(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	const docNo = "110101199001011234"

	recordID, err := s.SubmitKYC(ctx, "t1", userID, 1, "ID_CARD", docNo, "Alice")
	if err != nil {
		t.Fatalf("SubmitKYC() error = %v", err)
	}

	var gotHash []byte
	var version int16
	if err := s.store.pool.QueryRow(ctx, `SELECT doc_no_hash, doc_no_hash_version FROM kyc_records WHERE id = $1`, recordID).Scan(&gotHash, &version); err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, testKYCIndexKey(t))
	_, _ = mac.Write([]byte(docNo))
	if version != 2 {
		t.Fatalf("doc_no_hash_version = %d, want 2", version)
	}
	if !bytes.Equal(gotHash, mac.Sum(nil)) {
		t.Fatalf("doc_no_hash = %x, want HMAC-SHA256 %x", gotHash, mac.Sum(nil))
	}
	legacy := sha256.Sum256([]byte(docNo))
	if bytes.Equal(gotHash, legacy[:]) {
		t.Fatal("new KYC record must not store the legacy SHA-256 blind index")
	}

	var registryVersion int16
	if err := s.store.pool.QueryRow(ctx, `SELECT doc_no_hash_version FROM kyc_doc_registry WHERE doc_no_hash = $1`, gotHash).Scan(&registryVersion); err != nil {
		t.Fatal(err)
	}
	if registryVersion != 2 {
		t.Fatalf("registry version = %d, want 2", registryVersion)
	}

	storeUser := registerUser(t, s, "t1", "bobby")
	const storeDocNo = "110101199001011235"
	storeRecordID, err := s.store.SubmitKYCWithFiles(ctx, "t1", storeUser, 1, "ID_CARD", storeDocNo, "Bobby", "", "", "")
	if err != nil {
		t.Fatalf("SubmitKYCWithFiles() error = %v", err)
	}
	if err := s.store.pool.QueryRow(ctx, `SELECT doc_no_hash, doc_no_hash_version FROM kyc_records WHERE id = $1`, storeRecordID).Scan(&gotHash, &version); err != nil {
		t.Fatal(err)
	}
	mac.Reset()
	_, _ = mac.Write([]byte(storeDocNo))
	if version != 2 || !bytes.Equal(gotHash, mac.Sum(nil)) {
		t.Fatalf("file submission hash/version = %x/%d, want HMAC/2", gotHash, version)
	}
}

func TestSubmitKYCRejectsDocumentAlreadyApprovedUnderLegacySHA256(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	legacyUser := registerUser(t, s, "t1", "legacy")
	newUser := registerUser(t, s, "t1", "newuser")
	const docNo = "110101199001011234"
	legacyHash := sha256.Sum256([]byte(docNo))

	if _, err := s.store.pool.Exec(ctx, `
		INSERT INTO kyc_records (id, tenant_id, user_id, level, doc_type, doc_no_enc, doc_no_hash, name_enc, status, doc_no_hash_version)
		VALUES ('legacy-approved', 't1', $1, 1, 'ID_CARD', $2, $2, $3, 2, 1)`,
		legacyUser, legacyHash[:], sha256Hex("Legacy")); err != nil {
		t.Fatal(err)
	}

	if _, err := s.SubmitKYC(ctx, "t1", newUser, 1, "ID_CARD", docNo, "New User"); !errors.Is(err, ErrKYCDuplicateApproved) {
		t.Fatalf("SubmitKYC() error = %v, want ErrKYCDuplicateApproved", err)
	}
	if _, err := s.store.SubmitKYCWithFiles(ctx, "t1", newUser, 1, "ID_CARD", docNo, "New User", "", "", ""); !errors.Is(err, ErrKYCDuplicateApproved) {
		t.Fatalf("SubmitKYCWithFiles() error = %v, want ErrKYCDuplicateApproved", err)
	}
	var count int
	if err := s.store.pool.QueryRow(ctx, `SELECT count(*) FROM kyc_records WHERE user_id = $1`, newUser).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("legacy duplicate created %d pending records, want 0", count)
	}
}

func TestMigrateKYCIndexHashesBackfillsHMACForEncryptedLegacyRecords(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	const docNo = "110101199001011234"
	legacyHash := sha256.Sum256([]byte(docNo))
	docCipher, err := s.keys.EncryptString(docNo)
	if err != nil {
		t.Fatal(err)
	}
	nameCipher, err := s.keys.EncryptString("Alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.pool.Exec(ctx, `
		INSERT INTO kyc_records (id, tenant_id, user_id, level, doc_type, doc_no_enc, doc_no_hash, name_enc, status, doc_no_hash_version, doc_no_cipher, name_cipher)
		VALUES ('legacy-pending', 't1', $1, 1, 'ID_CARD', $2, $2, $3, 1, 1, $4, $5)`,
		userID, legacyHash[:], sha256Hex("Alice"), docCipher, nameCipher); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.pool.Exec(ctx, `
		INSERT INTO kyc_doc_registry (doc_no_hash, first_tenant_id, doc_no_hash_version)
		VALUES ($1, 't1', 1)`, legacyHash[:]); err != nil {
		t.Fatal(err)
	}

	migrated, err := s.MigrateKYCIndexHashes(ctx, 10)
	if err != nil {
		t.Fatalf("MigrateKYCIndexHashes() error = %v", err)
	}
	if migrated != 1 {
		t.Fatalf("migrated = %d, want 1", migrated)
	}

	var gotHash []byte
	var version int16
	if err := s.store.pool.QueryRow(ctx, `SELECT doc_no_hash, doc_no_hash_version FROM kyc_records WHERE id = 'legacy-pending'`).Scan(&gotHash, &version); err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, testKYCIndexKey(t))
	_, _ = mac.Write([]byte(docNo))
	if version != 2 || !bytes.Equal(gotHash, mac.Sum(nil)) {
		t.Fatalf("migrated hash/version = %x/%d, want HMAC/2", gotHash, version)
	}
	var registryCount int
	if err := s.store.pool.QueryRow(ctx, `SELECT count(*) FROM kyc_doc_registry WHERE doc_no_hash = $1 AND doc_no_hash_version = 2`, gotHash).Scan(&registryCount); err != nil {
		t.Fatal(err)
	}
	if registryCount != 1 {
		t.Fatalf("HMAC registry rows = %d, want 1", registryCount)
	}
	if migrated, err := s.MigrateKYCIndexHashes(ctx, 10); err != nil || migrated != 0 {
		t.Fatalf("second migration = %d, %v; want 0, nil", migrated, err)
	}
}

func TestMigrateKYCIndexHashesFailsClosedForHashOnlyLegacyRecord(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	legacyHash := sha256.Sum256([]byte("110101199001011234"))
	if _, err := s.store.pool.Exec(ctx, `
		INSERT INTO kyc_records (id, tenant_id, user_id, level, doc_type, doc_no_enc, doc_no_hash, name_enc, status, doc_no_hash_version)
		VALUES ('hash-only', 't1', $1, 1, 'ID_CARD', $2, $2, $3, 1, 1)`,
		userID, legacyHash[:], sha256Hex("Alice")); err != nil {
		t.Fatal(err)
	}

	if _, err := s.MigrateKYCIndexHashes(ctx, 10); !errors.Is(err, ErrKYCIndexMigrationRequired) {
		t.Fatalf("MigrateKYCIndexHashes() error = %v, want ErrKYCIndexMigrationRequired", err)
	}
	if err := s.ApproveKYC(ctx, "hash-only", "reviewer"); !errors.Is(err, ErrKYCIndexMigrationRequired) {
		t.Fatalf("ApproveKYC() error = %v, want ErrKYCIndexMigrationRequired", err)
	}
}

func TestLegacyKYCApprovalIsRejectedByDatabase(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "legacy")
	legacyHash := sha256.Sum256([]byte("110101199001011234"))
	if _, err := s.store.pool.Exec(ctx, `
		INSERT INTO kyc_records (id, tenant_id, user_id, level, doc_type, doc_no_enc, doc_no_hash, name_enc, status, doc_no_hash_version)
		VALUES ('legacy-pending-db', 't1', $1, 1, 'ID_CARD', $2, $2, $3, 1, 1)`,
		userID, legacyHash[:], sha256Hex("Legacy")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.pool.Exec(ctx, `UPDATE kyc_records SET status=2 WHERE id='legacy-pending-db'`); err == nil {
		t.Fatal("database must reject legacy v1 approval after migration")
	}
}

func TestKYCIndexKeyStateRejectsMismatchedKey(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	if err := s.EnsureKYCIndexKey(ctx); err != nil {
		t.Fatal(err)
	}
	other := s.WithKYCIndexKey(bytes.Repeat([]byte{0x6b}, 32))
	if err := other.EnsureKYCIndexKey(ctx); !errors.Is(err, ErrKYCIndexKeyMismatch) {
		t.Fatalf("mismatched key error = %v, want ErrKYCIndexKeyMismatch", err)
	}
}

func TestSubmitKYCRequiresIndexKey(t *testing.T) {
	s := setupAuth(t)
	userID := registerUser(t, s, "t1", "alice")
	withoutKey := NewServiceWithKeyring(s.store.WithKYCIndexKey(nil), s.keys)
	if _, err := withoutKey.SubmitKYC(context.Background(), "t1", userID, 1, "ID_CARD", "110101199001011234", "Alice"); !errors.Is(err, ErrKYCIndexKeyMissing) {
		t.Fatalf("SubmitKYC() error = %v, want ErrKYCIndexKeyMissing", err)
	}
}
