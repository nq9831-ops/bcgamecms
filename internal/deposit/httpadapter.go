package deposit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const maxHTTPResponseSize = 1 << 20

// HTTPAdapterConfig configures a channel's JSON order-query endpoint.
type HTTPAdapterConfig struct {
	ChannelID string
	BaseURL   string
	Token     string
	Timeout   time.Duration
}

// HTTPAdapter queries a payment channel over HTTP. The endpoint contract is
// GET {BaseURL}/orders/{order_id}, authenticated with a bearer token.
type HTTPAdapter struct {
	channelID string
	baseURL   string
	token     string
	client    *http.Client
}

// NewHTTPAdapter validates the channel configuration and builds an adapter.
func NewHTTPAdapter(cfg HTTPAdapterConfig) (*HTTPAdapter, error) {
	cfg.ChannelID = strings.TrimSpace(cfg.ChannelID)
	cfg.BaseURL = strings.TrimSpace(cfg.BaseURL)
	cfg.Token = strings.TrimSpace(cfg.Token)
	if cfg.ChannelID == "" {
		return nil, errors.New("deposit: HTTP adapter channel id is required")
	}
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("deposit: invalid HTTP adapter base URL %q", cfg.BaseURL)
	}
	if cfg.Token == "" {
		return nil, errors.New("deposit: HTTP adapter token is required")
	}
	if cfg.Timeout < 0 {
		return nil, errors.New("deposit: HTTP adapter timeout must not be negative")
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 5 * time.Second
	}
	return &HTTPAdapter{
		channelID: cfg.ChannelID,
		baseURL:   strings.TrimRight(cfg.BaseURL, "/"),
		token:     cfg.Token,
		client: &http.Client{
			Timeout: cfg.Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func (a *HTTPAdapter) QueryOrder(ctx context.Context, channelID, orderID string) (QueryResult, error) {
	if channelID != a.channelID {
		return QueryResult{}, fmt.Errorf("deposit: HTTP adapter registered for %q, not %q", a.channelID, channelID)
	}
	if strings.TrimSpace(orderID) == "" {
		return QueryResult{}, errors.New("deposit: order id is required")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		a.baseURL+"/orders/"+url.PathEscape(orderID), nil)
	if err != nil {
		return QueryResult{}, fmt.Errorf("deposit: build channel query: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Accept", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		return QueryResult{}, fmt.Errorf("deposit: query channel: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return QueryResult{State: ChannelOrderNotFound}, nil
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return QueryResult{}, fmt.Errorf("deposit: channel query returned HTTP %d", resp.StatusCode)
	}
	var body struct {
		State          string `json:"state"`
		ChannelOrderID string `json:"channel_order_id"`
		PaidMinor      int64  `json:"paid_minor"`
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPResponseSize+1))
	if err != nil {
		return QueryResult{}, fmt.Errorf("deposit: read channel response: %w", err)
	}
	if len(data) > maxHTTPResponseSize {
		return QueryResult{}, errors.New("deposit: channel response exceeds 1 MiB")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&body); err != nil {
		return QueryResult{}, fmt.Errorf("deposit: decode channel response: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return QueryResult{}, errors.New("deposit: decode channel response: multiple JSON values")
		}
		return QueryResult{}, fmt.Errorf("deposit: decode trailing channel response: %w", err)
	}
	var state ChannelOrderState
	switch strings.ToLower(strings.TrimSpace(body.State)) {
	case "pending":
		state = ChannelOrderPending
	case "paid":
		state = ChannelOrderPaid
	case "failed":
		state = ChannelOrderFailed
	case "not_found":
		state = ChannelOrderNotFound
	default:
		return QueryResult{}, fmt.Errorf("deposit: unsupported channel state %q", body.State)
	}
	if state != ChannelOrderPaid {
		return QueryResult{State: state}, nil
	}
	if body.PaidMinor <= 0 {
		return QueryResult{}, errors.New("deposit: paid channel order requires a positive paid_minor")
	}
	return QueryResult{State: state, ChannelOrderID: body.ChannelOrderID, PaidMinor: body.PaidMinor}, nil
}
