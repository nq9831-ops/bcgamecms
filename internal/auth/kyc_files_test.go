package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setupAuthWithFiles(t *testing.T) (*Service, *Store) {
	t.Helper()
	s := setupAuth(t)
	files, err := NewLocalKYCFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewLocalKYCFileStore: %v", err)
	}
	store, err := NewStoreWithFileStore(s.store.pool, files)
	if err != nil {
		t.Fatalf("NewStoreWithFileStore: %v", err)
	}
	store = store.WithKeyring(testKeyring(t))
	return NewServiceWithKeyring(store, testKeyring(t)), store
}

func TestNewStoreWithFilesRequiresDirectory(t *testing.T) {
	if _, err := NewStoreWithFiles(nil, ""); err == nil {
		t.Fatal("NewStoreWithFiles accepted an empty directory")
	}
	if _, err := NewStoreWithFiles(nil, t.TempDir()); err == nil {
		t.Fatal("NewStoreWithFiles accepted a nil pool")
	}
}

func TestSaveKYCDocumentStoresHashNamedFile(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	payload := []byte("\xff\xd8\xff\xe0jpeg-fixture\xff\xd9")

	fileID, err := store.SaveKYCDocument(ctx, "t1", userID, "front", bytes.NewReader(payload), "image/jpeg")
	if err != nil {
		t.Fatalf("save front: %v", err)
	}
	if fileID == "" {
		t.Fatal("SaveKYCDocument returned an empty id")
	}
	sum := sha256.Sum256(payload)
	wantHash := hex.EncodeToString(sum[:])
	var path, mime string
	var size int64
	var storedHash string
	var status int16
	if err := store.pool.QueryRow(ctx, `
		SELECT path, mime, bytes, sha256, status FROM kyc_files WHERE id = $1`, fileID).
		Scan(&path, &mime, &size, &storedHash, &status); err != nil {
		t.Fatalf("query file row: %v", err)
	}
	wantPath := "t1/" + userID + "/" + wantHash
	if path != wantPath || mime != "image/jpeg" || size != int64(len(payload)) || storedHash != wantHash || status != 1 {
		t.Fatalf("file row = path %q mime %q size %d hash %q status %d", path, mime, size, storedHash, status)
	}
	got, err := os.ReadFile(filepath.Join(store.fileStore.(*LocalKYCFileStore).root, filepath.FromSlash(path)))
	if err != nil {
		t.Fatalf("read stored file: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("stored file bytes differ from upload")
	}
	info, err := os.Stat(filepath.Join(store.fileStore.(*LocalKYCFileStore).root, "t1", userID))
	if err != nil {
		t.Fatalf("stat user directory: %v", err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("user directory mode = %o, want 700", info.Mode().Perm())
	}
}

func TestSaveKYCDocumentReplacesSameKind(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")

	firstID, err := store.SaveKYCDocument(ctx, "t1", userID, "front", strings.NewReader("first-image"), "image/png")
	if err != nil {
		t.Fatalf("save first: %v", err)
	}
	secondID, err := store.SaveKYCDocument(ctx, "t1", userID, "front", strings.NewReader("second-image"), "image/webp")
	if err != nil {
		t.Fatalf("save second: %v", err)
	}
	if firstID == secondID {
		t.Fatal("different content must create a different file id")
	}
	var firstStatus, secondStatus int16
	if err := store.pool.QueryRow(ctx, `SELECT status FROM kyc_files WHERE id = $1`, firstID).Scan(&firstStatus); err != nil {
		t.Fatalf("query first status: %v", err)
	}
	if err := store.pool.QueryRow(ctx, `SELECT status FROM kyc_files WHERE id = $1`, secondID).Scan(&secondStatus); err != nil {
		t.Fatalf("query second status: %v", err)
	}
	if firstStatus != 0 || secondStatus != 1 {
		t.Fatalf("replacement statuses = %d, %d; want 0, 1", firstStatus, secondStatus)
	}
	reusedID, err := store.SaveKYCDocument(ctx, "t1", userID, "front", strings.NewReader("second-image"), "image/webp")
	if err != nil {
		t.Fatalf("reupload same bytes: %v", err)
	}
	if reusedID != secondID {
		t.Fatalf("same bytes id = %q, want existing %q", reusedID, secondID)
	}
}

func TestSaveKYCDocumentRejectsInvalidInput(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	cases := []struct {
		name string
		kind string
		mime string
		data []byte
	}{
		{name: "kind", kind: "passport", mime: "image/png", data: []byte("x")},
		{name: "mime", kind: "front", mime: "application/pdf", data: []byte("x")},
		{name: "empty", kind: "front", mime: "image/png"},
		{name: "too large", kind: "front", mime: "image/png", data: make([]byte, 5<<20+1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := store.SaveKYCDocument(ctx, "t1", userID, tc.kind, bytes.NewReader(tc.data), tc.mime); err == nil {
				t.Fatal("SaveKYCDocument accepted invalid input")
			}
		})
	}
	var count int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM kyc_files WHERE tenant_id = 't1' AND user_id = $1`, userID).Scan(&count); err != nil {
		t.Fatalf("count files: %v", err)
	}
	if count != 0 {
		t.Fatalf("invalid uploads created %d rows", count)
	}
}

func TestSaveKYCDocumentKeepsFileWhenMetadataWriteFails(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	if _, err := store.pool.Exec(ctx, `DROP TABLE kyc_files`); err != nil {
		t.Fatalf("drop kyc_files: %v", err)
	}
	payload := []byte("image-bytes")
	sum := sha256.Sum256(payload)
	path := "t1/" + userID + "/" + hex.EncodeToString(sum[:])
	if _, err := store.SaveKYCDocument(ctx, "t1", userID, "front", bytes.NewReader(payload), "image/png"); err == nil {
		t.Fatal("SaveKYCDocument succeeded without kyc_files table")
	}
	files := store.fileStore.(*LocalKYCFileStore)
	if _, err := os.Stat(filepath.Join(files.root, filepath.FromSlash(path))); err != nil {
		t.Fatalf("published file was removed after metadata failure: %v", err)
	}
}

func TestOpenKYCDocumentLegacyAbsolutePaths(t *testing.T) {
	for _, tc := range []struct {
		name   string
		inside bool
	}{{name: "under root", inside: true}, {name: "outside root", inside: false}} {
		t.Run(tc.name, func(t *testing.T) {
			s, store := setupAuthWithFiles(t)
			ctx := context.Background()
			userID := registerUser(t, s, "t1", "alice")
			payload := []byte("legacy-image")
			fileID, err := store.SaveKYCDocument(ctx, "t1", userID, "front", strings.NewReader(string(payload)), "image/png")
			if err != nil {
				t.Fatalf("SaveKYCDocument: %v", err)
			}
			files := store.fileStore.(*LocalKYCFileStore)
			var path string
			if err := store.pool.QueryRow(ctx, `SELECT path FROM kyc_files WHERE id = $1`, fileID).Scan(&path); err != nil {
				t.Fatal(err)
			}
			legacyPath := filepath.Join(files.root, filepath.FromSlash(path))
			if !tc.inside {
				outsideRoot := t.TempDir()
				legacyPath = filepath.Join(outsideRoot, filepath.FromSlash(path))
				if err := os.MkdirAll(filepath.Dir(legacyPath), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(legacyPath, payload, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := store.pool.Exec(ctx, `UPDATE kyc_files SET path = $2 WHERE id = $1`, fileID, legacyPath); err != nil {
				t.Fatal(err)
			}
			reader, mime, err := store.OpenKYCDocument(ctx, "t1", userID, fileID)
			if !tc.inside {
				if !errors.Is(err, ErrInvalidKYCDocument) || reader != nil {
					t.Fatalf("outside-root open = %v, want ErrInvalidKYCDocument", err)
				}
				if _, err := files.Open(ctx, legacyPath); !errors.Is(err, ErrInvalidKYCDocument) {
					t.Fatalf("direct absolute open = %v, want ErrInvalidKYCDocument", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("legacy under-root open: %v", err)
			}
			defer reader.Close()
			got, err := io.ReadAll(reader)
			if err != nil || string(got) != string(payload) || mime != "image/png" {
				t.Fatalf("legacy document = %q, %q, %v", got, mime, err)
			}
			if _, err := files.Open(ctx, legacyPath); !errors.Is(err, ErrInvalidKYCDocument) {
				t.Fatalf("direct absolute open = %v, want ErrInvalidKYCDocument", err)
			}
		})
	}
}

func TestSaveKYCDocumentRejectsUnsafeTenantPath(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx := context.Background()
	userID := registerUser(t, s, "../escape", "alice")
	if _, err := store.SaveKYCDocument(ctx, "../escape", userID, "front", strings.NewReader("image"), "image/png"); err == nil {
		t.Fatal("SaveKYCDocument accepted a traversal tenant id")
	}
}

func TestSaveKYCDocumentRejectsForeignTenant(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	if _, err := store.SaveKYCDocument(ctx, "t2", userID, "front", strings.NewReader("image"), "image/png"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("foreign tenant error = %v, want ErrUserNotFound", err)
	}
}

func TestSubmitKYCWithFilesAndGetDetail(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	otherID := registerUser(t, s, "t1", "bobby")
	frontID, err := store.SaveKYCDocument(ctx, "t1", userID, "front", strings.NewReader("front"), "image/png")
	if err != nil {
		t.Fatalf("save front: %v", err)
	}
	selfieID, err := store.SaveKYCDocument(ctx, "t1", userID, "selfie", strings.NewReader("selfie"), "image/jpeg")
	if err != nil {
		t.Fatalf("save selfie: %v", err)
	}
	foreignID, err := store.SaveKYCDocument(ctx, "t1", otherID, "selfie", strings.NewReader("other"), "image/jpeg")
	if err != nil {
		t.Fatalf("save other selfie: %v", err)
	}
	if _, err := store.SubmitKYCWithFiles(ctx, "t1", userID, 1, "ID_CARD", "110101199001011234", "Alice", frontID, "", foreignID); err == nil {
		t.Fatal("SubmitKYCWithFiles accepted another user's file")
	}
	otherTenantUser := registerUser(t, s, "t2", "carol")
	otherTenantFile, err := store.SaveKYCDocument(ctx, "t2", otherTenantUser, "selfie", strings.NewReader("other tenant"), "image/jpeg")
	if err != nil {
		t.Fatalf("save other tenant selfie: %v", err)
	}
	if _, err := store.SubmitKYCWithFiles(ctx, "t1", userID, 1, "ID_CARD", "110101199001011234", "Alice", frontID, "", otherTenantFile); err == nil {
		t.Fatal("SubmitKYCWithFiles accepted another tenant's file")
	}

	recordID, err := store.SubmitKYCWithFiles(ctx, "t1", userID, 1, "ID_CARD", "110101199001011234", "Alice", frontID, "", selfieID)
	if err != nil {
		t.Fatalf("submit with files: %v", err)
	}
	detail, err := store.GetKYCRecord(ctx, "t1", userID)
	if err != nil {
		t.Fatalf("get detail: %v", err)
	}
	if detail.ID != recordID || detail.Level != 1 || detail.Status != 1 || detail.CrossTenantHit {
		t.Fatalf("unexpected detail: %+v", detail)
	}
	if detail.FrontFileID == nil || *detail.FrontFileID != frontID || detail.BackFileID != nil || detail.SelfieFileID == nil || *detail.SelfieFileID != selfieID {
		t.Fatalf("unexpected file ids: %+v", detail)
	}
	if detail.CreatedAt.IsZero() || detail.ReviewedAt != nil || detail.RejectCode != nil {
		t.Fatalf("unexpected review metadata: %+v", detail)
	}
	if err := s.RejectKYC(ctx, recordID, "reviewer-1", "DOC_MISMATCH"); err != nil {
		t.Fatalf("reject: %v", err)
	}
	detail, err = store.GetKYCRecord(ctx, "t1", userID)
	if err != nil {
		t.Fatalf("get rejected detail: %v", err)
	}
	if detail.Status != 3 || detail.RejectCode == nil || *detail.RejectCode != "DOC_MISMATCH" || detail.ReviewedAt == nil {
		t.Fatalf("rejected detail = %+v", detail)
	}
}

func TestSubmitKYCWithFilesEncryptsPII(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	recordID, err := store.SubmitKYCWithFiles(ctx, "t1", userID, 1, "ID_CARD", "110101199001011234", "Alice", "", "", "")
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	docNo, name, err := NewServiceWithKeyring(store, testKeyring(t)).RevealKYCDoc(ctx, recordID)
	if err != nil {
		t.Fatalf("reveal submitted pii: %v", err)
	}
	if docNo != "110101199001011234" || name != "Alice" {
		t.Fatal("revealed PII did not round trip")
	}
}

func TestGetKYCRecordNotFoundAndTenantScoped(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	if _, err := store.GetKYCRecord(ctx, "t1", userID); !errors.Is(err, ErrKYCRecordNotFound) {
		t.Fatalf("missing record error = %v, want ErrKYCRecordNotFound", err)
	}
	if _, err := store.SubmitKYCWithFiles(ctx, "t1", userID, 1, "ID_CARD", "110101199001011234", "Alice", "", "", ""); err != nil {
		t.Fatalf("submit without files: %v", err)
	}
	if _, err := store.GetKYCRecord(ctx, "t2", userID); !errors.Is(err, ErrKYCRecordNotFound) {
		t.Fatalf("foreign tenant error = %v, want ErrKYCRecordNotFound", err)
	}
}
