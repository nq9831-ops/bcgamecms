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
	"sync"
	"testing"
	"time"

	"bcgame/internal/auth/kyctest"
	"github.com/jackc/pgx/v5/pgxpool"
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
	store = store.WithKeyring(testKeyring(t)).WithKYCIndexKey(testKYCIndexKey(t))
	return NewServiceWithKeyring(store, testKeyring(t)).WithKYCIndexKey(testKYCIndexKey(t)), store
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
	payload := kyctest.JPEG(t)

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

func TestSaveKYCDocumentAcceptsSupportedImageFormats(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	for _, tc := range []struct {
		kind string
		mime string
	}{
		{kind: "front", mime: "image/jpeg"},
		{kind: "back", mime: "image/png"},
		{kind: "selfie", mime: "image/webp"},
	} {
		t.Run(tc.mime, func(t *testing.T) {
			if _, err := store.SaveKYCDocument(ctx, "t1", userID, tc.kind, bytes.NewReader(kyctest.Image(t, tc.mime)), tc.mime); err != nil {
				t.Fatalf("SaveKYCDocument(%s): %v", tc.mime, err)
			}
		})
	}
}

func TestSaveKYCDocumentRejectsContentMIMEMismatchAndMalformedImages(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	jpegData := kyctest.JPEG(t)
	pngData := kyctest.PNG(t)
	webpData := kyctest.WebP(t)
	badWebPSize := append([]byte(nil), webpData...)
	badWebPSize[4]++
	webpChunkOverrun := []byte{'R', 'I', 'F', 'F', 16, 0, 0, 0, 'W', 'E', 'B', 'P', 'V', 'P', '8', ' ', 20, 0, 0, 0, 0, 0, 0, 0}

	cases := []struct {
		name string
		mime string
		data []byte
	}{
		{name: "jpeg declared as png", mime: "image/png", data: jpegData},
		{name: "png declared as webp", mime: "image/webp", data: pngData},
		{name: "webp declared as jpeg", mime: "image/jpeg", data: webpData},
		{name: "jpeg magic without image", mime: "image/jpeg", data: []byte("\xff\xd8\xffnot-a-jpeg")},
		{name: "truncated jpeg", mime: "image/jpeg", data: jpegData[:10]},
		{name: "png magic without image", mime: "image/png", data: append([]byte("\x89PNG\r\n\x1a\n"), []byte("not-a-png")...)},
		{name: "truncated png", mime: "image/png", data: pngData[:20]},
		{name: "webp header without chunks", mime: "image/webp", data: []byte{'R', 'I', 'F', 'F', 4, 0, 0, 0, 'W', 'E', 'B', 'P'}},
		{name: "webp chunk overrun", mime: "image/webp", data: webpChunkOverrun},
		{name: "truncated webp", mime: "image/webp", data: webpData[:len(webpData)-1]},
		{name: "webp riff size mismatch", mime: "image/webp", data: badWebPSize},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := store.SaveKYCDocument(ctx, "t1", userID, "front", bytes.NewReader(tc.data), tc.mime); !errors.Is(err, ErrInvalidKYCDocument) {
				t.Fatalf("SaveKYCDocument error = %v, want ErrInvalidKYCDocument", err)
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

func TestSaveKYCDocumentReplacesSameKind(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")

	firstID, err := store.SaveKYCDocument(ctx, "t1", userID, "front", bytes.NewReader(kyctest.PNG(t)), "image/png")
	if err != nil {
		t.Fatalf("save first: %v", err)
	}
	secondID, err := store.SaveKYCDocument(ctx, "t1", userID, "front", bytes.NewReader(kyctest.WebP(t)), "image/webp")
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
	reusedID, err := store.SaveKYCDocument(ctx, "t1", userID, "front", bytes.NewReader(kyctest.WebP(t)), "image/webp")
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

type blockingSaveKYCFileStore struct {
	*LocalKYCFileStore
	entered     chan struct{}
	enteredOnce sync.Once
	release     chan struct{}
}

func (s *blockingSaveKYCFileStore) Save(ctx context.Context, tenantID, userID, kind string, data []byte, mime string) (string, error) {
	path, err := s.LocalKYCFileStore.Save(ctx, tenantID, userID, kind, data, mime)
	if err != nil {
		return "", err
	}
	s.enteredOnce.Do(func() { close(s.entered) })
	select {
	case <-s.release:
		return path, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

type signalingKYCReader struct {
	io.Reader
	read chan struct{}
	once sync.Once
}

func (r *signalingKYCReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.once.Do(func() { close(r.read) })
	return n, err
}

func TestSaveKYCDocumentGateDoesNotStarveUnrelatedQueries(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	userID := registerUser(t, s, "t1", "alice")
	firstImage := kyctest.PNG(t)
	secondImage := kyctest.PNG(t)
	secondImage = append(secondImage, 0)

	poolConfig, err := pgxpool.ParseConfig(s.store.pool.Config().ConnConfig.ConnString())
	if err != nil {
		t.Fatal(err)
	}
	poolConfig.MaxConns = 2
	poolConfig.MinConns = 0
	poolConfig.ConnConfig.RuntimeParams["search_path"] = authTestSchema
	limitedPool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(limitedPool.Close)

	local, err := NewLocalKYCFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := &blockingSaveKYCFileStore{
		LocalKYCFileStore: local,
		entered:           make(chan struct{}),
		release:           make(chan struct{}),
	}
	limitedStore, err := NewStoreWithFileStore(limitedPool, files)
	if err != nil {
		t.Fatal(err)
	}
	// Configured copies must share the same gate.
	copiedStore := limitedStore.WithKeyring(store.keys)
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(files.release) }) }
	t.Cleanup(release)

	firstDone := make(chan error, 1)
	go func() {
		_, err := limitedStore.SaveKYCDocument(ctx, "t1", userID, "front", bytes.NewReader(firstImage), "image/png")
		firstDone <- err
	}()
	select {
	case <-files.entered:
	case err := <-firstDone:
		t.Fatalf("first save finished before entering file store: %v", err)
	case <-ctx.Done():
		t.Fatal("first save did not enter file store")
	}

	secondRead := make(chan struct{})
	secondDone := make(chan error, 1)
	go func() {
		reader := &signalingKYCReader{Reader: bytes.NewReader(secondImage), read: secondRead}
		_, err := copiedStore.SaveKYCDocument(ctx, "t1", userID, "back", reader, "image/png")
		secondDone <- err
	}()
	select {
	case <-secondRead:
	case err := <-secondDone:
		t.Fatalf("second save finished before reading document: %v", err)
	case <-ctx.Done():
		t.Fatal("second save did not reach document read")
	}

	// The first Save holds one connection in storage I/O. Once the second Save
	// finishes its existence check, waiting for the gate must leave the other free.
	deadline := time.Now().Add(time.Second)
	for limitedPool.Stat().AcquiredConns() != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("waiting second save occupied the only free DB connection: %+v", limitedPool.Stat())
		}
		select {
		case err := <-secondDone:
			t.Fatalf("second save finished while first was blocked: %v", err)
		case <-ctx.Done():
			t.Fatal("timed out waiting for second save to release its existence-check connection")
		case <-time.After(10 * time.Millisecond):
		}
	}
	queryCtx, queryCancel := context.WithTimeout(ctx, time.Second)
	defer queryCancel()
	var one int
	if err := limitedPool.QueryRow(queryCtx, `SELECT 1`).Scan(&one); err != nil {
		t.Fatalf("unrelated SELECT 1 could not obtain a connection while second save waited: %v", err)
	}
	if one != 1 {
		t.Fatalf("SELECT 1 = %d, want 1", one)
	}
	select {
	case err := <-secondDone:
		t.Fatalf("second save finished while first was blocked: %v", err)
	default:
	}

	release()
	for name, done := range map[string]<-chan error{"first": firstDone, "second": secondDone} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s save failed: %v", name, err)
			}
		case <-ctx.Done():
			t.Fatalf("%s save did not finish after release", name)
		}
	}
	var count int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM kyc_files WHERE tenant_id = 't1' AND user_id = $1`, userID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("saved KYC files = %d, want 2", count)
	}
}

func TestSaveKYCDocumentKeepsFileWhenMetadataWriteFails(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	if _, err := store.pool.Exec(ctx, `DROP TABLE kyc_files`); err != nil {
		t.Fatalf("drop kyc_files: %v", err)
	}
	payload := kyctest.PNG(t)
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
			payload := kyctest.PNG(t)
			fileID, err := store.SaveKYCDocument(ctx, "t1", userID, "front", bytes.NewReader(payload), "image/png")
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
	frontID, err := store.SaveKYCDocument(ctx, "t1", userID, "front", bytes.NewReader(kyctest.PNG(t)), "image/png")
	if err != nil {
		t.Fatalf("save front: %v", err)
	}
	selfieID, err := store.SaveKYCDocument(ctx, "t1", userID, "selfie", bytes.NewReader(kyctest.JPEG(t)), "image/jpeg")
	if err != nil {
		t.Fatalf("save selfie: %v", err)
	}
	foreignID, err := store.SaveKYCDocument(ctx, "t1", otherID, "selfie", bytes.NewReader(kyctest.JPEG(t)), "image/jpeg")
	if err != nil {
		t.Fatalf("save other selfie: %v", err)
	}
	if _, err := store.SubmitKYCWithFiles(ctx, "t1", userID, 1, "ID_CARD", "110101199001011234", "Alice", frontID, "", foreignID); err == nil {
		t.Fatal("SubmitKYCWithFiles accepted another user's file")
	}
	otherTenantUser := registerUser(t, s, "t2", "carol")
	otherTenantFile, err := store.SaveKYCDocument(ctx, "t2", otherTenantUser, "selfie", bytes.NewReader(kyctest.JPEG(t)), "image/jpeg")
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
