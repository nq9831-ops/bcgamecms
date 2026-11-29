package auth

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"bcgame/internal/auth/kyctest"
)

func TestExpireKYCExpiresOnlyOverduePendingRecordsIdempotently(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	store := s.store.WithKYCExpiry(time.Hour)
	userID := registerUser(t, s, "t1", "alice")
	for _, row := range []struct {
		id, tenant, user string
		status           int16
		created          time.Time
	}{
		{"old", "t1", userID, 1, now.Add(-2 * time.Hour)},
		{"boundary", "t2", userID, 1, now.Add(-time.Hour)},
		{"fresh", "t1", userID, 1, now.Add(-time.Minute)},
		{"approved", "t1", userID, 2, now.Add(-2 * time.Hour)},
		{"rejected", "t1", userID, 3, now.Add(-2 * time.Hour)},
		{"expired", "t1", userID, 4, now.Add(-2 * time.Hour)},
	} {
		if _, err := store.pool.Exec(ctx, `
			INSERT INTO kyc_records
				(id, tenant_id, user_id, level, doc_type, doc_no_enc, doc_no_hash, name_enc, status, created_at)
			VALUES ($1, $2, $3, 1, 'ID_CARD', $4, $4, $4, $5, $6)`,
			row.id, row.tenant, row.user, []byte(row.id), row.status, row.created); err != nil {
			t.Fatal(err)
		}
	}

	count, err := store.ExpireKYC(ctx, now, 100)
	if err != nil || count != 2 {
		t.Fatalf("ExpireKYC = %d, %v; want 2, nil", count, err)
	}
	for _, id := range []string{"old", "boundary"} {
		var status int16
		var reviewedAt, expiresAt *time.Time
		if err := store.pool.QueryRow(ctx, `SELECT status, reviewed_at, expires_at FROM kyc_records WHERE id = $1`, id).
			Scan(&status, &reviewedAt, &expiresAt); err != nil {
			t.Fatal(err)
		}
		if status != 4 || reviewedAt == nil || !reviewedAt.Equal(now) || expiresAt == nil || !expiresAt.Equal(now) {
			t.Fatalf("%s after expiry = status %d, reviewed %v, expires %v", id, status, reviewedAt, expiresAt)
		}
	}
	for id, want := range map[string]int16{"fresh": 1, "approved": 2, "rejected": 3, "expired": 4} {
		var status int16
		if err := store.pool.QueryRow(ctx, `SELECT status FROM kyc_records WHERE id = $1`, id).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status != want {
			t.Fatalf("%s status = %d, want %d", id, status, want)
		}
	}
	count, err = store.ExpireKYC(ctx, now, 100)
	if err != nil || count != 0 {
		t.Fatalf("second ExpireKYC = %d, %v; want 0, nil", count, err)
	}
}

func TestExpireKYCUsesDefaultRetentionClockAndBoundedLimit(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	store := s.store
	store.now = func() time.Time { return now }
	userID := registerUser(t, s, "t1", "alice")
	for _, id := range []string{"expired-a", "expired-b", "not-expired"} {
		created := now.Add(-73 * time.Hour)
		if id == "not-expired" {
			created = now.Add(-71 * time.Hour)
		}
		if _, err := store.pool.Exec(ctx, `
			INSERT INTO kyc_records
				(id, tenant_id, user_id, level, doc_type, doc_no_enc, doc_no_hash, name_enc, status, created_at)
			VALUES ($1, 't1', $2, 1, 'ID_CARD', $3, $3, $3, 1, $4)`,
			id, userID, []byte(id), created); err != nil {
			t.Fatal(err)
		}
	}
	count, err := store.ExpireKYC(ctx, time.Time{}, 1)
	if err != nil || count != 1 {
		t.Fatalf("limited ExpireKYC = %d, %v; want 1, nil", count, err)
	}
	count, err = store.ExpireKYC(ctx, time.Time{}, 0)
	if err != nil || count != 1 {
		t.Fatalf("default-limit ExpireKYC = %d, %v; want 1, nil", count, err)
	}
	var pending int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM kyc_records WHERE status = 1`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 1 {
		t.Fatalf("pending records = %d, want only not-expired", pending)
	}
}

func TestExpireKYCPresetExpiryTakesPrecedenceAndIsPreserved(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	store := s.store.WithKYCExpiry(time.Hour)
	userID := registerUser(t, s, "t1", "alice")
	future := now.Add(24 * time.Hour)
	past := now.Add(-time.Minute)
	for _, row := range []struct {
		id      string
		created time.Time
		expires time.Time
	}{
		{"future-preset-old", now.Add(-2 * time.Hour), future},
		{"past-preset-recent", now.Add(-time.Minute), past},
	} {
		if _, err := store.pool.Exec(ctx, `
			INSERT INTO kyc_records
				(id, tenant_id, user_id, level, doc_type, doc_no_enc, doc_no_hash, name_enc, status, created_at, expires_at)
			VALUES ($1::text, 't1', $2, 1, 'ID_CARD', $1::bytea, $1::bytea, $1::bytea, 1, $3, $4)`,
			row.id, userID, row.created, row.expires); err != nil {
			t.Fatal(err)
		}
	}
	count, err := store.ExpireKYC(ctx, now, 100)
	if err != nil || count != 1 {
		t.Fatalf("ExpireKYC = %d, %v; want only past preset expired", count, err)
	}
	var status int16
	if err := store.pool.QueryRow(ctx, `SELECT status FROM kyc_records WHERE id = 'future-preset-old'`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != 1 {
		t.Fatalf("future preset status = %d, want pending", status)
	}
	var reviewedAt time.Time
	var expiresAt time.Time
	if err := store.pool.QueryRow(ctx, `SELECT reviewed_at, expires_at FROM kyc_records WHERE id = 'past-preset-recent'`).
		Scan(&reviewedAt, &expiresAt); err != nil {
		t.Fatal(err)
	}
	if !reviewedAt.Equal(now) || !expiresAt.Equal(past) {
		t.Fatalf("past preset reviewed_at = %v, expires_at = %v; want %v, %v", reviewedAt, expiresAt, now, past)
	}
}

// blockingPublishKYCFileStore makes the file visible to GC before Save returns,
// leaving a deterministic publication/metadata window for another Store.
type blockingPublishKYCFileStore struct {
	*LocalKYCFileStore
	published chan struct{}
	release   chan struct{}
}

func (s *blockingPublishKYCFileStore) Save(ctx context.Context, tenantID, userID, kind string, data []byte, mime string) (string, error) {
	path, err := s.LocalKYCFileStore.Save(ctx, tenantID, userID, kind, data, mime)
	if err != nil {
		return "", err
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(filepath.Join(s.root, filepath.FromSlash(path)), old, old); err != nil {
		return "", err
	}
	close(s.published)
	select {
	case <-s.release:
		return path, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func TestDeleteOrphanKYCFilesCoordinatesAcrossStoreInstances(t *testing.T) {
	s, storeA := setupAuthWithFiles(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	userID := registerUser(t, s, "t1", "alice")
	filesB := &blockingPublishKYCFileStore{
		LocalKYCFileStore: storeA.fileStore.(*LocalKYCFileStore),
		published:         make(chan struct{}),
		release:           make(chan struct{}),
	}
	storeB, err := NewStoreWithFileStore(s.store.pool, filesB)
	if err != nil {
		t.Fatal(err)
	}
	var releaseOnce sync.Once
	saveConsumed := false
	releaseSave := func() { releaseOnce.Do(func() { close(filesB.release) }) }
	saveResult := make(chan error, 1)
	go func() {
		_, err := storeB.SaveKYCDocument(ctx, "t1", userID, "selfie", bytes.NewReader(kyctest.PNG(t)), "image/png")
		saveResult <- err
	}()
	t.Cleanup(func() {
		releaseSave()
		if saveConsumed {
			return
		}
		select {
		case err := <-saveResult:
			saveConsumed = true
			if err != nil {
				t.Errorf("SaveKYCDocument: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("SaveKYCDocument did not unblock")
		}
	})
	select {
	case <-filesB.published:
	case err := <-saveResult:
		t.Fatalf("save finished before publication: %v", err)
	case <-ctx.Done():
		t.Fatal("timed out waiting for publication")
	}

	type gcResult struct {
		count int
		err   error
	}
	gcDone := make(chan gcResult, 1)
	go func() {
		count, err := storeA.DeleteOrphanKYCFiles(ctx, time.Now().Add(-time.Hour), 100)
		gcDone <- gcResult{count, err}
	}()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case result := <-gcDone:
			releaseSave()
			if err := <-saveResult; err != nil {
				t.Fatal(err)
			}
			saveConsumed = true
			t.Fatalf("GC completed during publication window: count=%d err=%v; file was not protected", result.count, result.err)
		case <-ticker.C:
			var blocked bool
			if err := s.store.pool.QueryRow(ctx, `
				SELECT EXISTS (
					SELECT 1 FROM pg_locks
					WHERE locktype = 'advisory' AND objsubid = 1 AND NOT granted
					AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
					AND classid = (($1::bigint >> 32) & 4294967295)::oid
					AND objid = ($1::bigint & 4294967295)::oid
				)`, kycFileGCAdvisoryLock).Scan(&blocked); err != nil {
				t.Fatal(err)
			}
			if blocked {
				releaseSave()
				if err := <-saveResult; err != nil {
					t.Fatal(err)
				}
				saveConsumed = true
				select {
				case result := <-gcDone:
					if result.err != nil || result.count != 0 {
						t.Fatalf("GC after metadata commit = %d, %v; want 0, nil", result.count, result.err)
					}
				case <-ctx.Done():
					t.Fatal("GC did not finish after save")
				}
				files, err := filesB.List(ctx)
				if err != nil || len(files) != 1 {
					t.Fatalf("files after GC = %+v, %v; want published selfie retained", files, err)
				}
				return
			}
		case <-ctx.Done():
			t.Fatal("GC did not block on the publication advisory lock")
		}
	}
}

func TestDeleteOrphanKYCFilesPreservesReferencesAndUnsafeEntries(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	paths := make([]string, 0, 3)
	for i, kind := range []string{"front", "back", "selfie"} {
		payload := append(kyctest.PNG(t), byte(i))
		fileID, err := store.SaveKYCDocument(ctx, "t1", userID, kind, bytes.NewReader(payload), "image/png")
		if err != nil {
			t.Fatal(err)
		}
		var path string
		if err := store.pool.QueryRow(ctx, `SELECT path FROM kyc_files WHERE id = $1`, fileID).Scan(&path); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	if _, err := store.pool.Exec(ctx, `DELETE FROM kyc_files WHERE path = $1`, paths[0]); err != nil {
		t.Fatal(err)
	}
	// An inactive metadata row is still a reference and must protect the file.
	if _, err := store.pool.Exec(ctx, `UPDATE kyc_files SET status = 0 WHERE path = $1`, paths[2]); err != nil {
		t.Fatal(err)
	}
	local := store.fileStore.(*LocalKYCFileStore)
	old := time.Now().Add(-2 * time.Hour)
	for _, path := range paths {
		if err := os.Chtimes(filepath.Join(local.root, filepath.FromSlash(path)), old, old); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	userDir := filepath.Join(local.root, "t1", userID)
	if err := os.Symlink(outside, filepath.Join(userDir, strings.Repeat("a", 64))); err != nil {
		t.Fatal(err)
	}
	deep := filepath.Join(userDir, "nested", strings.Repeat("b", 64))
	if err := os.MkdirAll(filepath.Dir(deep), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(deep, []byte("nested"), 0o600); err != nil {
		t.Fatal(err)
	}

	count, err := store.DeleteOrphanKYCFiles(ctx, time.Now().Add(-time.Hour), 100)
	if err != nil || count != 1 {
		t.Fatalf("DeleteOrphanKYCFiles = %d, %v; want 1, nil", count, err)
	}
	if _, err := os.Stat(filepath.Join(local.root, filepath.FromSlash(paths[0]))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("orphan still exists: %v", err)
	}
	for _, path := range paths[1:] {
		if _, err := os.Stat(filepath.Join(local.root, filepath.FromSlash(path))); err != nil {
			t.Fatalf("referenced file %q was removed: %v", path, err)
		}
	}
	for _, path := range []string{outside, deep, filepath.Join(userDir, strings.Repeat("a", 64))} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("unsafe path %q was removed: %v", path, err)
		}
	}
}

func TestDeleteOrphanKYCFilesUsesStrictMtimeThreshold(t *testing.T) {
	s, store := setupAuthWithFiles(t)
	ctx := context.Background()
	userID := registerUser(t, s, "t1", "alice")
	threshold := time.Now().Add(-time.Hour).Truncate(time.Second)
	for i, tc := range []struct {
		kind string
		when time.Time
	}{{"front", threshold.Add(-time.Second)}, {"back", threshold}, {"selfie", threshold.Add(time.Second)}} {
		payload := append(kyctest.PNG(t), byte(i))
		fileID, err := store.SaveKYCDocument(ctx, "t1", userID, tc.kind, bytes.NewReader(payload), "image/png")
		if err != nil {
			t.Fatal(err)
		}
		var path string
		if err := store.pool.QueryRow(ctx, `SELECT path FROM kyc_files WHERE id = $1`, fileID).Scan(&path); err != nil {
			t.Fatal(err)
		}
		if _, err := store.pool.Exec(ctx, `DELETE FROM kyc_files WHERE id = $1`, fileID); err != nil {
			t.Fatal(err)
		}
		fullPath := filepath.Join(store.fileStore.(*LocalKYCFileStore).root, filepath.FromSlash(path))
		if err := os.Chtimes(fullPath, tc.when, tc.when); err != nil {
			t.Fatal(err)
		}
	}
	count, err := store.DeleteOrphanKYCFiles(ctx, threshold, 100)
	if err != nil || count != 1 {
		t.Fatalf("DeleteOrphanKYCFiles = %d, %v; want only strictly older file", count, err)
	}
}

type recordingLocalKYCFileStore struct {
	*LocalKYCFileStore
	deleted []string
}

func (s *recordingLocalKYCFileStore) Delete(ctx context.Context, path string) error {
	s.deleted = append(s.deleted, path)
	return s.LocalKYCFileStore.Delete(ctx, path)
}

type failingListKYCFileStore struct {
	recordingKYCFileStore
	files     []KYCFileInfo
	failPath  string
	listErr   error
	deleteErr error
}

func (s *failingListKYCFileStore) List(context.Context) ([]KYCFileInfo, error) {
	return append([]KYCFileInfo(nil), s.files...), s.listErr
}

func (s *failingListKYCFileStore) Delete(ctx context.Context, path string) error {
	s.deleted = append(s.deleted, path)
	if path == s.failPath {
		return s.deleteErr
	}
	return nil
}

func TestDeleteOrphanKYCFilesContinuesAfterDeleteFailure(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	old := time.Now().Add(-2 * time.Hour)
	failure := errors.New("delete unavailable")
	files := &failingListKYCFileStore{
		recordingKYCFileStore: recordingKYCFileStore{},
		files: []KYCFileInfo{
			{Path: "t1/user/" + strings.Repeat("a", 64), ModTime: old},
			{Path: "t1/user/" + strings.Repeat("b", 64), ModTime: old},
			{Path: "t1/user/" + strings.Repeat("c", 64), ModTime: old},
			{Path: "../outside", ModTime: old},
		},
		failPath:  "t1/user/" + strings.Repeat("b", 64),
		deleteErr: failure,
	}
	store, err := NewStoreWithFileStore(s.store.pool, files)
	if err != nil {
		t.Fatal(err)
	}
	count, err := store.DeleteOrphanKYCFiles(ctx, time.Now().Add(-time.Hour), 100)
	if count != 2 || !errors.Is(err, failure) {
		t.Fatalf("DeleteOrphanKYCFiles = %d, %v; want 2 and delete failure", count, err)
	}
	if len(files.deleted) != 3 {
		t.Fatalf("delete attempts = %v, want all three valid files", files.deleted)
	}
}

func TestDeleteOrphanKYCFilesLimitsDeletionAttemptsAndProtectsLegacyAbsoluteReference(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	old := time.Now().Add(-2 * time.Hour)
	root := t.TempDir()
	local, err := NewLocalKYCFileStore(root)
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{
		"t1/user/" + strings.Repeat("a", 64),
		"t1/user/" + strings.Repeat("b", 64),
		"t1/user/" + strings.Repeat("c", 64),
	}
	files := &recordingLocalKYCFileStore{LocalKYCFileStore: local}
	if err := os.MkdirAll(filepath.Join(root, "t1", "user"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		fullPath := filepath.Join(root, filepath.FromSlash(path))
		if err := os.WriteFile(fullPath, []byte(path), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(fullPath, old, old); err != nil {
			t.Fatal(err)
		}
	}
	store, err := NewStoreWithFileStore(s.store.pool, files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.pool.Exec(ctx, `INSERT INTO kyc_files (id, tenant_id, user_id, kind, path, mime, bytes, sha256)
		VALUES ('legacy', 't1', 'user', 'front', $1, 'image/png', 1, 'hash')`, filepath.Join(root, filepath.FromSlash(paths[0]))); err != nil {
		t.Fatal(err)
	}
	count, err := store.DeleteOrphanKYCFiles(ctx, time.Now().Add(-time.Hour), 1)
	if err != nil || count != 1 {
		t.Fatalf("limited GC = %d, %v; want 1, nil", count, err)
	}
	if len(files.deleted) != 1 || files.deleted[0] != paths[1] {
		t.Fatalf("delete attempts = %v, want only first unreferenced path %q", files.deleted, paths[1])
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(paths[0]))); err != nil {
		t.Fatalf("legacy absolute reference was not protected: %v", err)
	}
}

func TestDeleteOrphanKYCFilesFailsClosedWithoutListingOrMetadata(t *testing.T) {
	s := setupAuth(t)
	ctx := context.Background()
	store, err := NewStoreWithFileStore(s.store.pool, &recordingKYCFileStore{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DeleteOrphanKYCFiles(ctx, time.Now(), 100); !errors.Is(err, ErrKYCFileListUnsupported) {
		t.Fatalf("unsupported GC error = %v", err)
	}
	files := &failingListKYCFileStore{files: []KYCFileInfo{{Path: "t1/user/" + strings.Repeat("a", 64), ModTime: time.Now().Add(-time.Hour)}}}
	store, err = NewStoreWithFileStore(s.store.pool, files)
	if err != nil {
		t.Fatal(err)
	}
	files.listErr = errors.New("list unavailable")
	count, err := store.DeleteOrphanKYCFiles(ctx, time.Now(), 100)
	if !errors.Is(err, files.listErr) || count != 0 || len(files.deleted) != 0 {
		t.Fatalf("listing failure GC = %d, %v, deletes %v", count, err, files.deleted)
	}
	files.listErr = nil
	if _, err := store.pool.Exec(ctx, `DROP TABLE kyc_files`); err != nil {
		t.Fatal(err)
	}
	count, err = store.DeleteOrphanKYCFiles(ctx, time.Now(), 100)
	if err == nil || count != 0 || len(files.deleted) != 0 {
		t.Fatalf("metadata failure GC = %d, %v, deletes %v", count, err, files.deleted)
	}
}
