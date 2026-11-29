package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	defaultKYCHTTPTimeout = 10 * time.Second
)

// HTTPKYCFileStore adapts an HTTP object-storage boundary without logging credentials.
type HTTPKYCFileStore struct {
	baseURL  string
	token    string
	client   *http.Client
	maxBytes int64
}

var _ KYCFileStore = (*HTTPKYCFileStore)(nil)

func NewHTTPKYCFileStore(baseURL, token string, timeout time.Duration, maxBytes int64) (*HTTPKYCFileStore, error) {
	baseURL = strings.TrimSpace(baseURL)
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Opaque != "" {
		return nil, fmt.Errorf("auth: invalid kyc file base URL")
	}
	if timeout <= 0 {
		timeout = defaultKYCHTTPTimeout
	}
	if maxBytes <= 0 {
		maxBytes = maxKYCDocumentBytes
	}
	return &HTTPKYCFileStore{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   token,
		client: &http.Client{
			Timeout:       timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		maxBytes: maxBytes,
	}, nil
}

func (s *HTTPKYCFileStore) Save(ctx context.Context, tenantID, userID, kind string, data []byte, mime string) (string, error) {
	if int64(len(data)) > s.maxBytes {
		return "", ErrKYCDocumentTooLarge
	}
	sum := sha256.Sum256(data)
	path := tenantID + "/" + userID + "/" + hex.EncodeToString(sum[:])
	response, err := s.do(ctx, http.MethodPut, path, bytes.NewReader(data), mime)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	return path, nil
}

func (s *HTTPKYCFileStore) Open(ctx context.Context, path string) (io.ReadCloser, error) {
	response, err := s.do(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return nil, err
	}
	if response.ContentLength > s.maxBytes {
		response.Body.Close()
		return nil, ErrKYCDocumentTooLarge
	}
	return &kycHTTPReadCloser{ReadCloser: response.Body, remaining: s.maxBytes}, nil
}

func (s *HTTPKYCFileStore) Delete(ctx context.Context, path string) error {
	response, err := s.do(ctx, http.MethodDelete, path, nil, "")
	if err != nil {
		return err
	}
	defer response.Body.Close()
	return nil
}

func (s *HTTPKYCFileStore) Stat(ctx context.Context, path string) (int64, error) {
	response, err := s.do(ctx, http.MethodHead, path, nil, "")
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.ContentLength > s.maxBytes {
		return 0, ErrKYCDocumentTooLarge
	}
	if response.ContentLength < 0 {
		return 0, nil
	}
	return response.ContentLength, nil
}

func (s *HTTPKYCFileStore) do(ctx context.Context, method, path string, body io.Reader, mime string) (*http.Response, error) {
	tenantID, userID, digest, err := parseKYCPath(path)
	if err != nil {
		return nil, err
	}
	endpoint := s.baseURL + "/" + url.PathEscape(tenantID) + "/" + url.PathEscape(userID) + "/" + url.PathEscape(digest)
	request, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, fmt.Errorf("auth: create kyc file request: %w", err)
	}
	if mime != "" {
		request.Header.Set("Content-Type", mime)
	}
	if s.token != "" {
		request.Header.Set("Authorization", "Bearer "+s.token)
	}
	response, err := s.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("auth: kyc file %s: %w", method, err)
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		response.Body.Close()
		return nil, fmt.Errorf("auth: kyc file %s returned HTTP %d", method, response.StatusCode)
	}
	return response, nil
}

// kycHTTPReadCloser also enforces limits when no Content-Length was supplied.
type kycHTTPReadCloser struct {
	io.ReadCloser
	remaining int64
}

func (r *kycHTTPReadCloser) Read(p []byte) (int, error) {
	if r.remaining < 0 {
		return 0, ErrKYCDocumentTooLarge
	}
	if len(p) == 0 {
		return r.ReadCloser.Read(p)
	}
	if r.remaining < int64(len(p)) {
		p = p[:r.remaining+1]
	}
	n, err := r.ReadCloser.Read(p)
	if int64(n) > r.remaining {
		r.ReadCloser.Close()
		r.remaining = -1
		return n, ErrKYCDocumentTooLarge
	}
	r.remaining -= int64(n)
	return n, err
}
