package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"bcgame/internal/auth/kyctest"
)

func TestLocalKYCFileStoreEnforcesModesWithRestrictiveUmask(t *testing.T) {
	root := filepath.Join(t.TempDir(), "files")
	previous := syscall.Umask(0o077)
	defer syscall.Umask(previous)
	store, err := NewLocalKYCFileStore(root)
	if err != nil {
		t.Fatal(err)
	}
	path, err := store.Save(context.Background(), "tenant", "user", "front", []byte("data"), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{root, filepath.Join(root, "tenant"), filepath.Join(root, "tenant", "user")} {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o700 {
			t.Fatalf("%s mode = %o, want 700", name, info.Mode().Perm())
		}
	}
	info, err := os.Stat(filepath.Join(root, filepath.FromSlash(path)))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %o, want 600", info.Mode().Perm())
	}
}

func TestNewStoreWithFilesBuildsLocalStore(t *testing.T) {
	service := setupAuth(t)
	root := t.TempDir()
	store, err := NewStoreWithFiles(service.store.pool, root)
	if err != nil {
		t.Fatalf("NewStoreWithFiles: %v", err)
	}
	local, ok := store.fileStore.(*LocalKYCFileStore)
	if !ok || !filepath.IsAbs(local.root) {
		t.Fatalf("file store = %T, want absolute LocalKYCFileStore", store.fileStore)
	}
}

func TestLocalKYCFileStoreRoundTripAndModes(t *testing.T) {
	root := t.TempDir()
	store, err := NewLocalKYCFileStore(root)
	if err != nil {
		t.Fatalf("NewLocalKYCFileStore: %v", err)
	}
	if !filepath.IsAbs(store.root) {
		t.Fatal("local store root is not absolute")
	}
	payload := []byte("local-document")
	wantPath := "tenant-one/user-one/16c70edd51c9bb7c34a18a85416e37480f9035602aa24799c9a63da417132160"
	path, err := store.Save(context.Background(), "tenant-one", "user-one", "front", payload, "image/png")
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if path != wantPath {
		t.Fatalf("path = %q, want %q", path, wantPath)
	}
	for _, dir := range []string{root, filepath.Join(root, "tenant-one"), filepath.Join(root, "tenant-one", "user-one")} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("stat directory: %v", err)
		}
		if info.Mode().Perm() != 0o700 {
			t.Fatalf("%s mode = %o, want 700", dir, info.Mode().Perm())
		}
	}
	info, err := os.Stat(filepath.Join(root, filepath.FromSlash(path)))
	if err != nil {
		t.Fatalf("stat file: %v", err)
	}
	if info.Mode().Perm() != 0o600 || info.Size() != int64(len(payload)) {
		t.Fatalf("file mode/size = %o/%d", info.Mode().Perm(), info.Size())
	}
	size, err := store.Stat(context.Background(), path)
	if err != nil || size != int64(len(payload)) {
		t.Fatalf("Stat = %d, %v", size, err)
	}
	reader, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if string(got) != string(payload) {
		t.Fatalf("Open returned %q", got)
	}
	if err := store.Delete(context.Background(), path); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := store.Stat(context.Background(), path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Stat after Delete = %v, want not exist", err)
	}
}

func TestNewLocalKYCFileStoreRejectsInvalidRoot(t *testing.T) {
	for _, root := range []string{"", "   "} {
		if _, err := NewLocalKYCFileStore(root); err == nil {
			t.Fatalf("accepted empty root %q", root)
		}
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewLocalKYCFileStore(file); err == nil {
		t.Fatal("accepted a regular file as root")
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	if _, err := NewLocalKYCFileStore(link); err == nil {
		t.Fatal("accepted a symlink root")
	}
}

func TestLocalKYCFileStoreRejectsUnsafePaths(t *testing.T) {
	root := t.TempDir()
	store, err := NewLocalKYCFileStore(root)
	if err != nil {
		t.Fatal(err)
	}
	valid, err := store.Save(context.Background(), "tenant", "user", "front", []byte("data"), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	hash := filepath.Base(valid)
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "tenant", "user", strings.Repeat("a", 64))); err != nil {
		t.Fatal(err)
	}
	dirPath := "tenant/user/" + strings.Repeat("b", 64)
	if err := os.Mkdir(filepath.Join(root, "tenant", "user", strings.Repeat("b", 64)), 0o700); err != nil {
		t.Fatal(err)
	}
	paths := []string{
		"", ".", "..", "/" + valid, "../" + valid, "tenant/../../" + hash,
		"tenant\\user\\" + hash, "tenant/user/" + strings.ToUpper(hash),
		"tenant/user/not-a-hash", "tenant/user/" + strings.Repeat("a", 63),
		"tenant/user/" + strings.Repeat("a", 64), dirPath,
		"tenant/user/" + strings.Repeat("a", 64) + "/extra",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			if reader, err := store.Open(context.Background(), path); err == nil {
				reader.Close()
				t.Fatal("Open accepted unsafe path")
			} else if !errors.Is(err, ErrInvalidKYCDocument) {
				t.Fatalf("Open error = %v, want ErrInvalidKYCDocument", err)
			}
			if err := store.Delete(context.Background(), path); !errors.Is(err, ErrInvalidKYCDocument) {
				t.Fatalf("Delete error = %v, want ErrInvalidKYCDocument", err)
			}
			if _, err := store.Stat(context.Background(), path); !errors.Is(err, ErrInvalidKYCDocument) {
				t.Fatalf("Stat error = %v, want ErrInvalidKYCDocument", err)
			}
		})
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("unsafe Delete removed outside file: %v", err)
	}
}

func TestLocalKYCFileStoreRejectsSymlinkDirectoriesAndInvalidSaves(t *testing.T) {
	root := t.TempDir()
	store, err := NewLocalKYCFileStore(root)
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "tenant")); err != nil {
		t.Fatal(err)
	}
	path := "tenant/user/" + strings.Repeat("c", 64)
	if _, err := store.Open(context.Background(), path); !errors.Is(err, ErrInvalidKYCDocument) {
		t.Fatalf("Open through symlink = %v", err)
	}
	if _, err := store.Save(context.Background(), "tenant", "user", "front", []byte("data"), "image/png"); !errors.Is(err, ErrInvalidKYCDocument) {
		t.Fatalf("Save through symlink = %v", err)
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatalf("wrote through symlink: %v, %v", entries, err)
	}
	for _, ids := range [][2]string{{"", "user"}, {"tenant", ""}, {"..", "user"}, {"tenant", "../user"}, {`tenant\user`, "user"}} {
		if _, err := store.Save(context.Background(), ids[0], ids[1], "front", []byte("data"), "image/png"); !errors.Is(err, ErrInvalidKYCDocument) {
			t.Fatalf("Save(%q, %q) = %v", ids[0], ids[1], err)
		}
	}
	if _, err := store.Save(context.Background(), "tenant", "user", "front", make([]byte, maxKYCDocumentBytes+1), "image/png"); !errors.Is(err, ErrKYCDocumentTooLarge) {
		t.Fatalf("oversized Save = %v", err)
	}
}

func TestLocalKYCFileStoreNormalizeStoredPath(t *testing.T) {
	root := t.TempDir()
	store, err := NewLocalKYCFileStore(root)
	if err != nil {
		t.Fatal(err)
	}
	path := "tenant/user/" + strings.Repeat("a", 64)
	for _, input := range []string{path, filepath.Join(root, filepath.FromSlash(path))} {
		got, err := store.normalizeStoredPath(input)
		if err != nil || got != path {
			t.Fatalf("normalizeStoredPath(%q) = %q, %v", input, got, err)
		}
	}
	for _, input := range []string{
		root + "-other/" + path,
		root + "/tenant/../" + path,
		filepath.Join(root, "tenant", "user", strings.Repeat("A", 64)),
		filepath.Join(root, path) + "/extra",
		filepath.Join(root, "tenant", "user", "not-a-hash"),
		"../" + path,
	} {
		if got, err := store.normalizeStoredPath(input); !errors.Is(err, ErrInvalidKYCDocument) {
			t.Fatalf("normalizeStoredPath(%q) = %q, %v, want ErrInvalidKYCDocument", input, got, err)
		}
	}
}

func TestLocalKYCFileStoreListSkipsUnsafeEntries(t *testing.T) {
	root := t.TempDir()
	store, err := NewLocalKYCFileStore(root)
	if err != nil {
		t.Fatal(err)
	}
	path, err := store.Save(context.Background(), "tenant", "user", "front", []byte("listed"), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	userDir := filepath.Join(root, "tenant", "user")
	for _, name := range []string{"invalid", strings.Repeat("A", 64), ".kyc-temp"} {
		if err := os.WriteFile(filepath.Join(userDir, name), []byte("skip"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(userDir, "directory"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(userDir, filepath.Base(path)), filepath.Join(userDir, strings.Repeat("d", 64))); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, strings.Repeat("e", 64)), []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "linked-tenant")); err != nil {
		t.Fatal(err)
	}
	deep := filepath.Join(userDir, "directory", strings.Repeat("f", 64))
	if err := os.WriteFile(deep, []byte("wrong shape"), 0o600); err != nil {
		t.Fatal(err)
	}
	var lister KYCFileLister = store
	files, err := lister.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(files) != 1 || files[0].Path != path || files[0].Size != 6 || files[0].ModTime.IsZero() {
		t.Fatalf("List = %+v", files)
	}
	if _, err := os.Stat(filepath.Join(userDir, "invalid")); err != nil {
		t.Fatalf("List deleted an unsafe file: %v", err)
	}
	if _, err := store.Save(context.Background(), "tenant", "user", "front", []byte("listed"), "image/png"); err != nil {
		t.Fatalf("repeat Save: %v", err)
	}
	entries, err := os.ReadDir(userDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".kyc-") && entry.Name() != ".kyc-temp" {
			t.Fatal("temporary file survived atomic Save")
		}
	}
}

func TestHTTPKYCFileStoreOperations(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		hash := "43cc23fa52b87b4cc1d02b5b114154151d6adddb17c9fddc06b027fa99e24008"
		wantPath := "/files/tenant/user/" + hash
		if r.URL.Path != wantPath {
			t.Errorf("path = %q, want %q", r.URL.Path, wantPath)
		}
		switch r.Method {
		case http.MethodPut:
			body, err := io.ReadAll(r.Body)
			if err != nil || string(body) != "document" || r.Header.Get("Content-Type") != "image/png" {
				t.Errorf("PUT body/type = %q/%q/%v", body, r.Header.Get("Content-Type"), err)
			}
			w.WriteHeader(http.StatusCreated)
		case http.MethodGet:
			_, _ = io.WriteString(w, "document")
		case http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case http.MethodHead:
			w.Header().Set("Content-Length", "8")
		default:
			t.Errorf("unexpected method %s", r.Method)
		}
	}))
	defer server.Close()
	store, err := NewHTTPKYCFileStore(server.URL+"/files/", "test-token", time.Second, 1024)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	path, err := store.Save(ctx, "tenant", "user", "front", []byte("document"), "image/png")
	if err != nil || path != "tenant/user/43cc23fa52b87b4cc1d02b5b114154151d6adddb17c9fddc06b027fa99e24008" {
		t.Fatalf("Save = %q, %v", path, err)
	}
	reader, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(reader)
	if err != nil || string(body) != "document" {
		t.Fatalf("Open = %q, %v", body, err)
	}
	reader.Close()
	if size, err := store.Stat(ctx, path); err != nil || size != 8 {
		t.Fatalf("Stat = %d, %v", size, err)
	}
	if err := store.Delete(ctx, path); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if calls.Load() != 4 {
		t.Fatalf("requests = %d, want 4", calls.Load())
	}
	if _, ok := any(store).(KYCFileLister); ok {
		t.Fatal("HTTP store must not implement List")
	}
}

func TestHTTPKYCFileStoreRejectsRedirectsWithoutContactingTarget(t *testing.T) {
	const token = "redirect-secret-token"
	var targetCalls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetCalls.Add(1)
		if r.Header.Get("Authorization") == "Bearer "+token {
			t.Error("redirect leaked Authorization to target")
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/capture", http.StatusFound)
	}))
	defer source.Close()
	store, err := NewHTTPKYCFileStore(source.URL, token, time.Second, 1024)
	if err != nil {
		t.Fatal(err)
	}
	path := "tenant/user/" + strings.Repeat("a", 64)
	operations := []struct {
		name string
		run  func() error
	}{
		{name: "Save", run: func() error {
			_, err := store.Save(context.Background(), "tenant", "user", "front", []byte("document"), "image/png")
			return err
		}},
		{name: "Open", run: func() error {
			reader, err := store.Open(context.Background(), path)
			if reader != nil {
				reader.Close()
			}
			return err
		}},
		{name: "Delete", run: func() error { return store.Delete(context.Background(), path) }},
		{name: "Stat", run: func() error { _, err := store.Stat(context.Background(), path); return err }},
	}
	for _, operation := range operations {
		t.Run(operation.name, func(t *testing.T) {
			err := operation.run()
			if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
				t.Fatalf("redirect error = %v, want normal HTTP 302 error", err)
			}
			if strings.Contains(err.Error(), token) {
				t.Fatalf("error leaked token: %v", err)
			}
			if got := targetCalls.Load(); got != 0 {
				t.Fatalf("redirect target requests = %d, want 0", got)
			}
		})
	}
}

func TestHTTPKYCFileStoreValidatesConfigurationAndDefaults(t *testing.T) {
	for _, base := range []string{"", "ftp://example.com", "http://", "https://example.com?x=1", "https://example.com/#fragment", "://bad"} {
		if _, err := NewHTTPKYCFileStore(base, "", time.Second, 100); err == nil {
			t.Fatalf("accepted base URL %q", base)
		}
	}
	store, err := NewHTTPKYCFileStore("https://example.com", "", 0, 0)
	if err != nil {
		t.Fatalf("defaults: %v", err)
	}
	if _, err := store.Save(context.Background(), "tenant", "user", "front", make([]byte, maxKYCDocumentBytes+1), "image/png"); !errors.Is(err, ErrKYCDocumentTooLarge) {
		t.Fatalf("default size limit = %v", err)
	}
	if store.client.Timeout <= 0 {
		t.Fatal("default timeout is not positive")
	}
	for _, path := range []string{"/tenant/user/" + strings.Repeat("a", 64), "../x", `tenant\user`, "tenant/user/nope"} {
		if _, err := store.Open(context.Background(), path); !errors.Is(err, ErrInvalidKYCDocument) {
			t.Fatalf("Open(%q) = %v", path, err)
		}
		if err := store.Delete(context.Background(), path); !errors.Is(err, ErrInvalidKYCDocument) {
			t.Fatalf("Delete(%q) = %v", path, err)
		}
		if _, err := store.Stat(context.Background(), path); !errors.Is(err, ErrInvalidKYCDocument) {
			t.Fatalf("Stat(%q) = %v", path, err)
		}
	}
}

func TestHTTPKYCFileStoreErrorsAndTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/slow") {
			time.Sleep(80 * time.Millisecond)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "private-response-body")
	}))
	defer server.Close()
	store, err := NewHTTPKYCFileStore(server.URL, "secret-token", 15*time.Millisecond, 1024)
	if err != nil {
		t.Fatal(err)
	}
	path := "tenant/user/" + strings.Repeat("a", 64)
	if _, err := store.Save(context.Background(), "tenant", "user", "front", []byte("x"), "image/png"); err == nil {
		t.Fatal("Save accepted 503")
	} else if strings.Contains(err.Error(), "private-response-body") || strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("error leaked response or token: %v", err)
	}
	if reader, err := store.Open(context.Background(), path); err == nil {
		reader.Close()
		t.Fatal("Open accepted 503")
	}
	if _, err := store.Stat(context.Background(), path); err == nil {
		t.Fatal("Stat accepted 503")
	}
	if err := store.Delete(context.Background(), path); err == nil {
		t.Fatal("Delete accepted 503")
	}
	store.baseURL = server.URL + "/slow"
	if _, err := store.Open(context.Background(), path); err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout error = %v", err)
	}
}

func TestHTTPKYCFileStoreEnforcesReadAndStatLimits(t *testing.T) {
	hash := strings.Repeat("a", 64)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", "11")
			return
		}
		if strings.HasPrefix(r.URL.Path, "/length") {
			w.Header().Set("Content-Length", "11")
		} else {
			w.(http.Flusher).Flush()
		}
		_, _ = io.WriteString(w, "01234567890")
	}))
	defer server.Close()
	store, err := NewHTTPKYCFileStore(server.URL, "", time.Second, 10)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Stat(context.Background(), "tenant/user/"+hash); !errors.Is(err, ErrKYCDocumentTooLarge) {
		t.Fatalf("Stat limit = %v", err)
	}
	store.baseURL = server.URL + "/head"
	if _, err := store.Stat(context.Background(), "tenant/user/"+hash); !errors.Is(err, ErrKYCDocumentTooLarge) {
		t.Fatalf("HEAD limit = %v", err)
	}
	store.baseURL = server.URL + "/length"
	if reader, err := store.Open(context.Background(), "tenant/user/"+hash); !errors.Is(err, ErrKYCDocumentTooLarge) {
		if reader != nil {
			reader.Close()
		}
		t.Fatalf("Content-Length limit = %v", err)
	}
	store.baseURL = server.URL
	reader, err := store.Open(context.Background(), "tenant/user/"+hash)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(reader); !errors.Is(err, ErrKYCDocumentTooLarge) {
		t.Fatalf("stream limit = %v", err)
	}
	reader.Close()
}

func TestHTTPKYCFileStoreAllowsExactAndVeryLargeLimits(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "0123456789")
	}))
	defer server.Close()
	for _, limit := range []int64{10, 1<<63 - 1} {
		store, err := NewHTTPKYCFileStore(server.URL, "", time.Second, limit)
		if err != nil {
			t.Fatal(err)
		}
		reader, err := store.Open(context.Background(), "tenant/user/"+strings.Repeat("a", 64))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(reader)
		reader.Close()
		if err != nil || string(body) != "0123456789" {
			t.Fatalf("limit %d: body = %q, error = %v", limit, body, err)
		}
	}
}

type recordingKYCFileStore struct {
	savedPath  string
	saveCalls  int
	openedPath string
	openErr    error
	deleted    []string
	data       []byte
}

func (s *recordingKYCFileStore) Save(_ context.Context, tenantID, userID, _ string, data []byte, _ string) (string, error) {
	s.saveCalls++
	s.data = append([]byte(nil), data...)
	if s.savedPath != "" {
		return s.savedPath, nil
	}
	sum := sha256.Sum256(data)
	return tenantID + "/" + userID + "/" + hex.EncodeToString(sum[:]), nil
}

func (s *recordingKYCFileStore) Open(_ context.Context, path string) (io.ReadCloser, error) {
	s.openedPath = path
	if s.openErr != nil {
		return nil, s.openErr
	}
	return io.NopCloser(strings.NewReader("document")), nil
}

func (s *recordingKYCFileStore) Delete(_ context.Context, path string) error {
	s.deleted = append(s.deleted, path)
	return nil
}

func (s *recordingKYCFileStore) Stat(context.Context, string) (int64, error) { return 8, nil }

func TestStoreFileStoreIntegrationAndOpenOwnership(t *testing.T) {
	service := setupAuth(t)
	files := &recordingKYCFileStore{savedPath: "t1/user/" + strings.Repeat("a", 64)}
	store, err := NewStoreWithFileStore(service.store.pool, files)
	if err != nil {
		t.Fatal(err)
	}
	if store.WithKeyring(testKeyring(t)).fileStore != files {
		t.Fatal("WithKeyring lost the file store")
	}
	if _, err := NewStoreWithFileStore(nil, files); err == nil {
		t.Fatal("accepted nil pool")
	}
	if _, err := NewStoreWithFileStore(service.store.pool, nil); err == nil {
		t.Fatal("accepted nil file store")
	}
	ctx := context.Background()
	userID := registerUser(t, service, "t1", "alice")
	otherID := registerUser(t, service, "t1", "bobby")
	payload := kyctest.PNG(t)
	fileID, err := store.SaveKYCDocument(ctx, "t1", userID, "front", bytes.NewReader(payload), "image/png")
	if err != nil {
		t.Fatalf("SaveKYCDocument: %v", err)
	}
	if !bytes.Equal(files.data, payload) || files.saveCalls != 1 {
		t.Fatalf("file store save calls/data = %d/%q", files.saveCalls, files.data)
	}
	var path, mime string
	if err := store.pool.QueryRow(ctx, `SELECT path, mime FROM kyc_files WHERE id = $1`, fileID).Scan(&path, &mime); err != nil {
		t.Fatal(err)
	}
	if path != files.savedPath || mime != "image/png" {
		t.Fatalf("stored path/mime = %q/%q", path, mime)
	}
	reader, gotMime, err := store.OpenKYCDocument(ctx, "t1", userID, fileID)
	if err != nil || gotMime != "image/png" || files.openedPath != files.savedPath {
		t.Fatalf("OpenKYCDocument = %q, %v, opened %q", gotMime, err, files.openedPath)
	}
	body, err := io.ReadAll(reader)
	if err != nil || string(body) != "document" {
		t.Fatalf("opened body = %q, %v", body, err)
	}
	reader.Close()
	for _, tc := range []struct{ tenant, user, id string }{{"t2", userID, fileID}, {"t1", otherID, fileID}, {"t1", userID, "missing"}} {
		files.openedPath = ""
		if reader, _, err := store.OpenKYCDocument(ctx, tc.tenant, tc.user, tc.id); !errors.Is(err, ErrKYCDocumentNotFound) {
			t.Fatalf("foreign/missing open = %v", err)
		} else if reader != nil {
			reader.Close()
			t.Fatal("denied open returned a reader")
		}
		if files.openedPath != "" {
			t.Fatal("denied metadata lookup opened a file")
		}
	}
	if _, err := store.pool.Exec(ctx, `UPDATE kyc_files SET status = 0 WHERE id = $1`, fileID); err != nil {
		t.Fatal(err)
	}
	files.openedPath = ""
	if _, _, err := store.OpenKYCDocument(ctx, "t1", userID, fileID); !errors.Is(err, ErrKYCDocumentNotFound) || files.openedPath != "" {
		t.Fatalf("inactive open = %v, opened %q", err, files.openedPath)
	}
}

func TestStoreRequiresFileStorageAndKeepsMetadataFailureOrphan(t *testing.T) {
	if _, _, err := (&Store{}).OpenKYCDocument(context.Background(), "t1", "user", "file"); !errors.Is(err, ErrKYCFileNotConfigured) {
		t.Fatalf("unconfigured open = %v", err)
	}
	if _, err := (&Store{}).SaveKYCDocument(context.Background(), "t1", "user", "front", strings.NewReader("x"), "image/png"); !errors.Is(err, ErrKYCFileNotConfigured) {
		t.Fatalf("unconfigured save = %v", err)
	}
	service := setupAuth(t)
	userID := registerUser(t, service, "t1", "alice")
	files := &recordingKYCFileStore{savedPath: "t1/user/" + strings.Repeat("b", 64)}
	store, err := NewStoreWithFileStore(service.store.pool, files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.pool.Exec(context.Background(), `DROP TABLE kyc_files`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveKYCDocument(context.Background(), "t1", userID, "front", bytes.NewReader(kyctest.PNG(t)), "image/png"); err == nil {
		t.Fatal("SaveKYCDocument succeeded without metadata table")
	}
	if files.saveCalls != 1 || len(files.deleted) != 0 {
		t.Fatalf("metadata failure save/delete calls = %d/%v", files.saveCalls, files.deleted)
	}
}

func TestStoreOpenPropagatesStorageErrors(t *testing.T) {
	service := setupAuth(t)
	files := &recordingKYCFileStore{savedPath: "t1/user/" + strings.Repeat("c", 64)}
	store, err := NewStoreWithFileStore(service.store.pool, files)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	userID := registerUser(t, service, "t1", "alice")
	fileID, err := store.SaveKYCDocument(ctx, "t1", userID, "front", bytes.NewReader(kyctest.PNG(t)), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	// A storage failure must be surfaced rather than replaced with not-found.
	files.savedPath = "t1/user/" + strings.Repeat("d", 64)
	files.openErr = errors.New("storage unavailable")
	if _, err := store.pool.Exec(ctx, `UPDATE kyc_files SET path = $2 WHERE id = $1`, fileID, files.savedPath); err != nil {
		t.Fatal(err)
	}
	reader, _, err := store.OpenKYCDocument(ctx, "t1", userID, fileID)
	if !errors.Is(err, files.openErr) || reader != nil {
		t.Fatalf("OpenKYCDocument = %v, want storage error", err)
	}
	if files.openedPath != files.savedPath {
		t.Fatal("storage did not receive the persisted path")
	}
}
