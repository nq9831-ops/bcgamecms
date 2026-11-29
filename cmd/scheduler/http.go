package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

const (
	maxHTTPResponseBytes = 1 << 20
	schedulerHTTPTimeout = 10 * time.Second
)

type schedulerHTTPClient struct {
	client *http.Client
	token  string
}

type httpStatusError struct {
	statusCode int
	status     string
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("scheduler: HTTP status %s", e.status)
}

type networkError struct {
	err error
}

func (e *networkError) Error() string {
	// url.Error includes the complete request URL, which may contain credentials.
	// Preserve the transport cause for diagnostics without logging that URL.
	var urlErr *url.Error
	if errors.As(e.err, &urlErr) {
		return fmt.Sprintf("scheduler: HTTP network error: %v", urlErr.Err)
	}
	return fmt.Sprintf("scheduler: HTTP network error: %v", e.err)
}
func (e *networkError) Unwrap() error { return e.err }

type responseTooLargeError struct{}

func (*responseTooLargeError) Error() string {
	return fmt.Sprintf("scheduler: HTTP response exceeds %d bytes", maxHTTPResponseBytes)
}

func newSchedulerHTTPClient(token string) *schedulerHTTPClient {
	return &schedulerHTTPClient{
		client: &http.Client{
			Timeout: schedulerHTTPTimeout,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		token: token,
	}
}

func (c *schedulerHTTPClient) do(ctx context.Context, method, endpoint string, body []byte, tenantID string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("scheduler: build HTTP request: %w", err)
	}
	req.Header.Set("X-Request-ID", newRequestID())
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if tenantID != "" {
		req.Header.Set("X-Tenant-ID", tenantID)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &networkError{err: err}
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPResponseBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &networkError{err: err}
	}
	if len(data) > maxHTTPResponseBytes {
		return nil, &responseTooLargeError{}
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, &httpStatusError{statusCode: resp.StatusCode, status: resp.Status}
	}
	return data, nil
}

func classifyHTTPError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	var statusErr *httpStatusError
	if errors.As(err, &statusErr) {
		switch {
		case statusErr.statusCode >= 400 && statusErr.statusCode < 500:
			return "client"
		case statusErr.statusCode >= 500 && statusErr.statusCode < 600:
			return "server"
		default:
			return "protocol"
		}
	}
	var networkErr *networkError
	if errors.As(err, &networkErr) {
		return "network"
	}
	var sizeErr *responseTooLargeError
	if errors.As(err, &sizeErr) {
		return "protocol"
	}
	return "protocol"
}

func newRequestID() string {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(value[:])
}
