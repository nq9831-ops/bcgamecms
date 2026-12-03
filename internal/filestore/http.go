package filestore

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type HTTP struct {
	baseURL  string
	token    string
	client   *http.Client
	maxBytes int64
}

func NewHTTP(baseURL, token string, timeout time.Duration, maxBytes int64) (*HTTP, error) {
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, fmt.Errorf("filestore: invalid base URL %q", baseURL)
	}
	if token == "" {
		return nil, fmt.Errorf("filestore: empty token")
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	if maxBytes <= 0 {
		return nil, fmt.Errorf("filestore: maxBytes must be positive")
	}
	return &HTTP{
		baseURL:  strings.TrimRight(baseURL, "/"),
		token:    token,
		client:   &http.Client{Timeout: timeout},
		maxBytes: maxBytes,
	}, nil
}

func (s *HTTP) Save(ctx context.Context, tenantID, namespace, kind string, data []byte, mime string) (string, error) {
	if int64(len(data)) > s.maxBytes {
		return "", ErrTooLarge
	}
	key, err := buildKey(tenantID, namespace, data)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, s.baseURL+"/"+key, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("Content-Type", mime)
	resp, err := s.client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("filestore: save status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", err
	}
	returned := strings.TrimSpace(string(body))
	if returned == "" {
		return key, nil
	}
	if _, _, _, err := parseKey(returned); err != nil {
		return "", err
	}
	return returned, nil
}

func (s *HTTP) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if _, _, _, err := parseKey(key); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.baseURL+"/"+key, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("filestore: open status %d", resp.StatusCode)
	}
	return resp.Body, nil
}

func (s *HTTP) Delete(ctx context.Context, key string) error {
	if _, _, _, err := parseKey(key); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, s.baseURL+"/"+key, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("filestore: delete status %d", resp.StatusCode)
	}
	return nil
}

func (s *HTTP) Stat(ctx context.Context, key string) (int64, error) {
	rc, err := s.Open(ctx, key)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rc.Close() }()
	return io.Copy(io.Discard, io.LimitReader(rc, s.maxBytes+1))
}

func (s *HTTP) List(ctx context.Context) ([]FileInfo, error) {
	return nil, fmt.Errorf("filestore: HTTP backend does not support listing")
}
