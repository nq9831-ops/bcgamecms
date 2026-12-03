package filestore

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHTTPRoundTrip(t *testing.T) {
	local, err := NewLocal(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		key := r.URL.Path[len("/files/"):]
		switch r.Method {
		case http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			saved, err := local.Save(r.Context(), "t1", "media", "image/png", body, r.Header.Get("Content-Type"))
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(saved))
		case http.MethodGet:
			rc, err := local.Open(r.Context(), key)
			if err != nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			defer func() { _ = rc.Close() }()
			_, _ = io.Copy(w, rc)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(server.Close)

	s, err := NewHTTP(server.URL+"/files", "tok", 5*time.Second, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	key, err := s.Save(ctx, "t1", "media", "image/png", []byte("via-http"), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	rc, err := s.Open(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(body) != "via-http" {
		t.Fatalf("body=%q", body)
	}
}

func TestHTTPRejectsBadConfig(t *testing.T) {
	for _, baseURL := range []string{"", "ftp://x", "http://"} {
		if _, err := NewHTTP(baseURL, "tok", time.Second, 1<<20); err == nil {
			t.Fatalf("baseURL=%q must be rejected", baseURL)
		}
	}
	if _, err := NewHTTP("https://example.com/files", "", time.Second, 1<<20); err == nil {
		t.Fatal("empty token must be rejected")
	}
}
