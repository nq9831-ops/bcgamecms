package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// HTTPConfig configures an email or SMS HTTP provider.
type HTTPConfig struct {
	URL     string
	Token   string
	Timeout time.Duration
}

// HTTPSender delivers rendered messages to an HTTP notification provider.
type HTTPSender struct {
	channel Channel
	url     string
	token   string
	client  *http.Client
}

// NewHTTPSender creates a sender for ChannelEmail or ChannelSMS.
func NewHTTPSender(channel Channel, cfg HTTPConfig) (*HTTPSender, error) {
	if channel != ChannelEmail && channel != ChannelSMS {
		return nil, fmt.Errorf("notify: HTTP sender requires email or sms channel")
	}
	parsed, err := url.Parse(cfg.URL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, fmt.Errorf("notify: HTTP sender URL must be an absolute http(s) URL")
	}
	if parsed.User != nil {
		return nil, fmt.Errorf("notify: HTTP sender URL must not contain credentials")
	}
	if strings.TrimSpace(cfg.Token) == "" {
		return nil, fmt.Errorf("notify: HTTP sender token is required")
	}
	if cfg.Timeout <= 0 {
		return nil, fmt.Errorf("notify: HTTP sender timeout must be positive")
	}
	return &HTTPSender{
		channel: channel, url: cfg.URL, token: cfg.Token,
		client: &http.Client{Timeout: cfg.Timeout},
	}, nil
}

type httpMessage struct {
	EventID   string         `json:"event_id"`
	Topic     string         `json:"topic"`
	Recipient string         `json:"recipient"`
	Subject   string         `json:"subject"`
	Body      string         `json:"body"`
	Payload   map[string]any `json:"payload"`
}

// Send posts one provider message. Provider response bodies are never logged.
func (s *HTTPSender) Send(ctx context.Context, msg Message) error {
	payload := msg.Payload
	if payload == nil {
		payload = map[string]any{}
	}
	body, err := json.Marshal(httpMessage{
		EventID: msg.EventID, Topic: msg.Topic, Recipient: msg.UserID,
		Subject: msg.Subject, Body: msg.Body, Payload: payload,
	})
	if err != nil {
		return fmt.Errorf("notify: encode %s provider request: %w", s.channel, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("notify: create %s provider request: %w", s.channel, err)
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("notify: send %s provider request: %w", s.channel, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("notify: %s provider returned HTTP status %d", s.channel, resp.StatusCode)
	}
	return nil
}
