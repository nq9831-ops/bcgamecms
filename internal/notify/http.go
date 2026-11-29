package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// DeliveryError classifies a provider failure without retaining request or
// response content. StatusCode is zero for local encoding or transport errors.
type DeliveryError struct {
	Channel    Channel
	StatusCode int
	Retryable  bool
	RetryAfter time.Duration
	cause      error
}

// Error returns metadata safe for logs and the outbox last_error column.
func (e *DeliveryError) Error() string {
	outcome := "permanent"
	if e.Retryable {
		outcome = "retryable"
	}
	if e.StatusCode != 0 {
		return fmt.Sprintf("notify: %s delivery failed: %s provider response (HTTP %d)", e.Channel, outcome, e.StatusCode)
	}
	return fmt.Sprintf("notify: %s delivery failed: %s request error", e.Channel, outcome)
}

// Unwrap preserves context cancellation and deadline identity.
func (e *DeliveryError) Unwrap() error { return e.cause }

// IsPermanent reports whether err identifies a non-retryable delivery failure.
func IsPermanent(err error) bool {
	var deliveryErr *DeliveryError
	return errors.As(err, &deliveryErr) && !deliveryErr.Retryable
}

// IsTemporary reports whether err identifies a retryable delivery failure.
func IsTemporary(err error) bool {
	var deliveryErr *DeliveryError
	return errors.As(err, &deliveryErr) && deliveryErr.Retryable
}

const maxProviderResponseBytes = 64 << 10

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
	if strings.IndexFunc(cfg.Token, unicode.IsControl) >= 0 {
		return nil, fmt.Errorf("notify: HTTP sender token contains invalid characters")
	}
	if cfg.Timeout <= 0 {
		return nil, fmt.Errorf("notify: HTTP sender timeout must be positive")
	}
	return &HTTPSender{
		channel: channel, url: cfg.URL, token: cfg.Token,
		client: &http.Client{
			Timeout:       cfg.Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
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
		return &DeliveryError{Channel: s.channel, cause: errors.New("invalid JSON payload")}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, bytes.NewReader(body))
	if err != nil {
		return &DeliveryError{Channel: s.channel, cause: errors.New("invalid provider request")}
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		var cause error = errors.New("network request failed")
		if errors.Is(err, context.Canceled) {
			cause = context.Canceled
		} else if errors.Is(err, context.DeadlineExceeded) {
			cause = context.DeadlineExceeded
		}
		return &DeliveryError{Channel: s.channel, Retryable: true, cause: cause}
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return &DeliveryError{
			Channel: s.channel, StatusCode: resp.StatusCode,
			Retryable:  resp.StatusCode == http.StatusTooManyRequests || (resp.StatusCode >= http.StatusInternalServerError && resp.StatusCode <= 599),
			RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), time.Now()),
			cause:      errors.New("provider rejected request"),
		}
	}
	if err := validateProviderSuccessResponse(resp); err != nil {
		var deliveryErr *DeliveryError
		if errors.As(err, &deliveryErr) {
			deliveryErr.Channel = s.channel
			deliveryErr.StatusCode = resp.StatusCode
		}
		return err
	}
	return nil
}

func validateProviderSuccessResponse(resp *http.Response) error {
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxProviderResponseBytes+1))
	if err != nil {
		return &DeliveryError{Retryable: true, cause: errors.New("read provider response failed")}
	}
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return nil
	}
	if len(body) > maxProviderResponseBytes {
		return &DeliveryError{cause: errors.New("malformed provider response")}
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(body, &object); err != nil || object == nil {
		return &DeliveryError{cause: errors.New("malformed provider response")}
	}
	return nil
}

func parseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds <= 0 {
			return 0
		}
		const maxDuration = time.Duration(1<<63 - 1)
		if seconds > int64(maxDuration/time.Second) {
			return maxDuration
		}
		return time.Duration(seconds) * time.Second
	}
	when, err := http.ParseTime(value)
	if err != nil {
		return 0
	}
	if delay := when.Sub(now); delay > 0 {
		return delay
	}
	return 0
}
