package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bcgame/internal/auth"
	"bcgame/internal/auth/kyctest"
)

func authEnv(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestParseAuthKYCIndexKey(t *testing.T) {
	key := bytes.Repeat([]byte{0x5a}, 32)
	for _, tc := range []struct {
		name       string
		raw        string
		production bool
		want       []byte
		wantErr    bool
	}{
		{name: "base64", raw: base64.StdEncoding.EncodeToString(key), want: key},
		{name: "hex", raw: hex.EncodeToString(key), want: key},
		{name: "production missing", production: true, wantErr: true},
		{name: "development missing"},
		{name: "invalid in development", raw: "bad-key", wantErr: true},
		{name: "invalid in production", raw: "bad-key", production: true, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseAuthKYCIndexKey(tc.raw, tc.production)
			if tc.wantErr {
				if err == nil {
					t.Fatal("parseAuthKYCIndexKey() error = nil, want configuration error")
				}
				return
			}
			if err != nil {
				t.Fatalf("parseAuthKYCIndexKey() error = %v", err)
			}
			if !bytes.Equal(got, tc.want) {
				t.Fatalf("parseAuthKYCIndexKey() = %x, want %x", got, tc.want)
			}
		})
	}
}

func TestNewAuthStoreRejectsInvalidConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name   string
		values map[string]string
		want   string
	}{
		{
			name:   "local and HTTP backends",
			values: map[string]string{"KYC_FILES_DIR": "/tmp/kyc", "KYC_FILE_STORE_URL": "https://files.example.com"},
			want:   "KYC_FILES_DIR and KYC_FILE_STORE_URL are mutually exclusive",
		},
		{
			name:   "whitespace around backend settings",
			values: map[string]string{"KYC_FILES_DIR": " /tmp/kyc ", "KYC_FILE_STORE_URL": " https://files.example.com "},
			want:   "KYC_FILES_DIR and KYC_FILE_STORE_URL are mutually exclusive",
		},
		{
			name:   "invalid timeout",
			values: map[string]string{"KYC_FILE_STORE_URL": "https://files.example.com", "KYC_FILE_STORE_TIMEOUT": "nope"},
			want:   "KYC_FILE_STORE_TIMEOUT",
		},
		{
			name:   "zero timeout",
			values: map[string]string{"KYC_FILE_STORE_URL": "https://files.example.com", "KYC_FILE_STORE_TIMEOUT": "0s"},
			want:   "KYC_FILE_STORE_TIMEOUT",
		},
		{
			name:   "negative timeout",
			values: map[string]string{"KYC_FILE_STORE_URL": "https://files.example.com", "KYC_FILE_STORE_TIMEOUT": "-1s"},
			want:   "KYC_FILE_STORE_TIMEOUT",
		},
		{
			name:   "invalid max bytes",
			values: map[string]string{"KYC_FILE_STORE_URL": "https://files.example.com", "KYC_FILE_STORE_MAX_BYTES": "nope"},
			want:   "KYC_FILE_STORE_MAX_BYTES",
		},
		{
			name:   "zero max bytes",
			values: map[string]string{"KYC_FILE_STORE_URL": "https://files.example.com", "KYC_FILE_STORE_MAX_BYTES": "0"},
			want:   "KYC_FILE_STORE_MAX_BYTES",
		},
		{
			name:   "negative max bytes",
			values: map[string]string{"KYC_FILE_STORE_URL": "https://files.example.com", "KYC_FILE_STORE_MAX_BYTES": "-1"},
			want:   "KYC_FILE_STORE_MAX_BYTES",
		},
		{
			name:   "invalid pending TTL",
			values: map[string]string{"KYC_PENDING_TTL": "0s"},
			want:   "KYC_PENDING_TTL",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := newAuthStore(nil, authEnv(tc.values))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("newAuthStore() error = %v, want configuration error containing %q", err, tc.want)
			}
		})
	}
}

func TestNewAuthStoreDoesNotExposeHTTPTokenInErrors(t *testing.T) {
	_, err := newAuthStore(nil, authEnv(map[string]string{
		"KYC_FILE_STORE_URL":     "https://files.example.com",
		"KYC_FILE_STORE_TOKEN":   "secret-token-value",
		"KYC_FILE_STORE_TIMEOUT": "invalid",
	}))
	if err == nil || strings.Contains(err.Error(), "secret-token-value") {
		t.Fatalf("newAuthStore() error = %v, must not expose token", err)
	}
}

func TestNewAuthStoreLocalBackend(t *testing.T) {
	h, _, pool, _ := setupHandlerWithStore(t)
	userID := registerAndGetUserID(t, h, "localuser")
	dir := t.TempDir()
	store, err := newAuthStore(pool, authEnv(map[string]string{"KYC_FILES_DIR": dir}))
	if err != nil {
		t.Fatal(err)
	}
	data := kyctest.PNG(t)
	fileID, err := store.SaveKYCDocument(context.Background(), "t1", userID, "front", bytes.NewReader(data), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	path := filepath.Join(dir, "t1", userID, hex.EncodeToString(sum[:]))
	stored, err := os.ReadFile(path)
	if err != nil || string(stored) != string(data) {
		t.Fatalf("local file = %q, %v; want %q", stored, err, data)
	}
	reader, _, err := store.OpenKYCDocument(context.Background(), "t1", userID, fileID)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	opened, err := io.ReadAll(reader)
	if err != nil || string(opened) != string(data) {
		t.Fatalf("opened file = %q, %v; want %q", opened, err, data)
	}
}

func TestNewAuthStoreHTTPBackend(t *testing.T) {
	h, _, pool, _ := setupHandlerWithStore(t)
	userID := registerAndGetUserID(t, h, "httpuser")
	type request struct {
		method, path, authorization, contentType string
		body                                     []byte
	}
	requests := make(chan request, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read failed", http.StatusInternalServerError)
			return
		}
		requests <- request{r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type"), body}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	store, err := newAuthStore(pool, authEnv(map[string]string{
		"KYC_FILE_STORE_URL":   server.URL + "/files/",
		"KYC_FILE_STORE_TOKEN": "test-bearer-token",
	}))
	if err != nil {
		t.Fatal(err)
	}
	payload := kyctest.PNG(t)
	if _, err := store.SaveKYCDocument(context.Background(), "t1", userID, "front", bytes.NewReader(payload), "image/png"); err != nil {
		t.Fatal(err)
	}
	got := <-requests
	if got.method != http.MethodPut {
		t.Fatalf("method = %q, want PUT", got.method)
	}
	if !strings.HasPrefix(got.path, "/files/t1/"+userID+"/") {
		t.Fatalf("path = %q, want tenant/user/digest path", got.path)
	}
	if got.authorization != "Bearer test-bearer-token" {
		t.Fatalf("Authorization = %q, want bearer token", got.authorization)
	}
	if got.contentType != "image/png" || !bytes.Equal(got.body, payload) {
		t.Fatalf("request content type/body = %q/%q", got.contentType, got.body)
	}
}

func TestNewAuthStoreWithoutBackend(t *testing.T) {
	store, err := newAuthStore(nil, authEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveKYCDocument(context.Background(), "t1", "user", "front", strings.NewReader("document"), "image/png"); !errors.Is(err, auth.ErrKYCFileNotConfigured) {
		t.Fatalf("SaveKYCDocument() error = %v, want ErrKYCFileNotConfigured", err)
	}
}

func TestAuthGCUnavailableBackendStatus(t *testing.T) {
	_, _, pool, _ := setupHandlerWithStore(t)
	for _, tc := range []struct {
		name   string
		values map[string]string
		want   int
	}{
		{name: "HTTP backend", values: map[string]string{"KYC_FILE_STORE_URL": "https://files.example.com"}, want: http.StatusNotImplemented},
		{name: "no backend", values: map[string]string{}, want: http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := newAuthStore(pool, authEnv(tc.values))
			if err != nil {
				t.Fatal(err)
			}
			handler := newHandler(auth.NewService(store), nil, "test-admin-token")
			rec := postInternalJSON(t, handler, "/internal/kyc/gc", "test-admin-token", map[string]any{})
			if rec.Code != tc.want {
				t.Fatalf("GC status = %d, want %d; body=%s", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}
