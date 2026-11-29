package withdraw

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode"
)

const (
	defaultHTTPPayoutTimeout = 5 * time.Second
	maxHTTPPayoutResponse    = 1 << 20
)

// HTTPAdapterConfig configures a generic JSON payout provider. ChannelID is
// populated by ParseHTTPAdapterConfigs and is used only in diagnostics.
type HTTPAdapterConfig struct {
	ChannelID string
	BaseURL   string
	Token     string
	Timeout   time.Duration
}

// HTTPAdapter implements PayoutAdapter using POST {BaseURL}/payouts and
// GET {BaseURL}/payouts/{withdrawal_id}. Both endpoints accept and return JSON
// and require Authorization: Bearer <Token>.
type HTTPAdapter struct {
	channelID string
	baseURL   string
	token     string
	client    *http.Client
}

// NewHTTPAdapter validates provider configuration before any request is sent.
func NewHTTPAdapter(cfg HTTPAdapterConfig) (*HTTPAdapter, error) {
	cfg.ChannelID = strings.TrimSpace(cfg.ChannelID)
	cfg.BaseURL = strings.TrimSpace(cfg.BaseURL)
	cfg.Token = strings.TrimSpace(cfg.Token)
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("withdraw: invalid HTTP payout base URL")
	}
	if cfg.Token == "" {
		return nil, errors.New("withdraw: HTTP payout token is required")
	}
	if strings.IndexFunc(cfg.Token, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return nil, errors.New("withdraw: HTTP payout token must not contain whitespace or control characters")
	}
	if cfg.Timeout < 0 {
		return nil, errors.New("withdraw: HTTP payout timeout must not be negative")
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = defaultHTTPPayoutTimeout
	}
	return &HTTPAdapter{
		channelID: cfg.ChannelID,
		baseURL:   strings.TrimRight(cfg.BaseURL, "/"),
		token:     cfg.Token,
		client:    &http.Client{Timeout: cfg.Timeout},
	}, nil
}

// ParseHTTPAdapterConfigs parses PAYOUT_HTTP_CHANNELS. An empty environment
// value means no HTTP channels. Unknown fields, trailing JSON, invalid URLs,
// empty tokens and missing or non-positive timeouts fail fast.
func ParseHTTPAdapterConfigs(raw string) (map[string]HTTPAdapterConfig, error) {
	configs := make(map[string]HTTPAdapterConfig)
	if strings.TrimSpace(raw) == "" {
		return configs, nil
	}
	var wire map[string]struct {
		BaseURL string `json:"base_url"`
		Token   string `json:"token"`
		Timeout string `json:"timeout"`
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return nil, fmt.Errorf("withdraw: parse PAYOUT_HTTP_CHANNELS: %w", err)
	}
	if wire == nil {
		return nil, errors.New("withdraw: PAYOUT_HTTP_CHANNELS must be a JSON object")
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("withdraw: PAYOUT_HTTP_CHANNELS contains trailing JSON")
		}
		return nil, fmt.Errorf("withdraw: PAYOUT_HTTP_CHANNELS trailing data: %w", err)
	}

	names := make([]string, 0, len(wire))
	for name := range wire {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		channelID := strings.TrimSpace(name)
		if channelID == "" {
			return nil, errors.New("withdraw: HTTP payout channel name is required")
		}
		entry := wire[name]
		if strings.TrimSpace(entry.Timeout) == "" {
			return nil, fmt.Errorf("withdraw: HTTP payout channel %q timeout is required", channelID)
		}
		timeout, err := time.ParseDuration(entry.Timeout)
		if err != nil || timeout <= 0 {
			return nil, fmt.Errorf("withdraw: HTTP payout channel %q has invalid timeout %q", channelID, entry.Timeout)
		}
		cfg := HTTPAdapterConfig{
			ChannelID: channelID, BaseURL: entry.BaseURL, Token: entry.Token, Timeout: timeout,
		}
		if _, err := NewHTTPAdapter(cfg); err != nil {
			return nil, fmt.Errorf("withdraw: HTTP payout channel %q: %w", channelID, err)
		}
		configs[channelID] = cfg
	}
	return configs, nil
}

func (a *HTTPAdapter) Submit(ctx context.Context, in PayoutRequest) (PayoutResult, error) {
	if err := validateHTTPPayoutRequest(in); err != nil {
		return unknownHTTPPayout("PAYOUT_HTTP_INVALID_REQUEST", err)
	}
	body, err := json.Marshal(in)
	if err != nil {
		return unknownHTTPPayout("PAYOUT_HTTP_INVALID_REQUEST", err)
	}
	return a.do(ctx, http.MethodPost, "/payouts", in, body)
}

func (a *HTTPAdapter) Query(ctx context.Context, in PayoutRequest) (PayoutResult, error) {
	if err := validateHTTPPayoutRequest(in); err != nil {
		return unknownHTTPPayout("PAYOUT_HTTP_INVALID_REQUEST", err)
	}
	return a.do(ctx, http.MethodGet, "/payouts/"+url.PathEscape(in.WithdrawalID), in, nil)
}

func validateHTTPPayoutRequest(in PayoutRequest) error {
	if strings.TrimSpace(in.WithdrawalID) == "" || strings.TrimSpace(in.IdempotencyKey) == "" {
		return errors.New("withdraw: HTTP payout requires withdrawal_id and idempotency_key")
	}
	if strings.IndexFunc(in.IdempotencyKey, func(r rune) bool { return r == '\r' || r == '\n' }) >= 0 {
		return errors.New("withdraw: HTTP payout idempotency key is invalid")
	}
	return nil
}

func (a *HTTPAdapter) do(ctx context.Context, method, path string, in PayoutRequest, body []byte) (PayoutResult, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.baseURL+path, reader)
	if err != nil {
		return unknownHTTPPayout("PAYOUT_HTTP_INVALID_REQUEST", err)
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Idempotency-Key", in.IdempotencyKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.client.Do(req)
	if err != nil {
		code := "PAYOUT_HTTP_TRANSPORT"
		if errors.Is(err, context.DeadlineExceeded) {
			code = "PAYOUT_HTTP_TIMEOUT"
		} else if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
			code = "PAYOUT_HTTP_TIMEOUT"
		}
		return unknownHTTPPayout(code, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return unknownHTTPPayout("PAYOUT_HTTP_STATUS", fmt.Errorf("withdraw: payout provider returned HTTP %d", resp.StatusCode))
	}

	payload, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPPayoutResponse+1))
	if err != nil {
		return unknownHTTPPayout("PAYOUT_HTTP_RESPONSE", err)
	}
	if len(payload) > maxHTTPPayoutResponse {
		return unknownHTTPPayout("PAYOUT_HTTP_RESPONSE", errors.New("withdraw: payout provider response exceeds 1 MiB"))
	}
	var wire struct {
		Status    string `json:"status"`
		Reference string `json:"reference"`
		ErrorCode string `json:"error_code"`
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return unknownHTTPPayout("PAYOUT_HTTP_RESPONSE", fmt.Errorf("withdraw: decode payout provider response: %w", err))
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return unknownHTTPPayout("PAYOUT_HTTP_RESPONSE", errors.New("withdraw: payout provider returned trailing JSON"))
		}
		return unknownHTTPPayout("PAYOUT_HTTP_RESPONSE", fmt.Errorf("withdraw: decode trailing payout response: %w", err))
	}

	status, ok := mapHTTPPayoutStatus(wire.Status)
	if !ok {
		return unknownHTTPPayout("PAYOUT_HTTP_RESPONSE", fmt.Errorf("withdraw: unsupported payout provider status %q", wire.Status))
	}
	if status == PayoutSucceeded && strings.TrimSpace(wire.Reference) == "" {
		return unknownHTTPPayout("PAYOUT_HTTP_RESPONSE", errors.New("withdraw: successful payout response requires a channel reference"))
	}
	return PayoutResult{Status: status, Reference: wire.Reference, ErrorCode: wire.ErrorCode}, nil
}

func mapHTTPPayoutStatus(status string) (int16, bool) {
	switch status {
	case "pending":
		return PayoutPending, true
	case "succeeded":
		return PayoutSucceeded, true
	case "failed":
		return PayoutFailed, true
	case "unknown":
		return PayoutUnknown, true
	default:
		return 0, false
	}
}

func unknownHTTPPayout(code string, cause error) (PayoutResult, error) {
	return PayoutResult{Status: PayoutUnknown, ErrorCode: code}, fmt.Errorf("withdraw: payout result unknown (%s): %w", code, cause)
}
