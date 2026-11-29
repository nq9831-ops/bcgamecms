package deposit

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	CallbackTimestampHeader = "X-Channel-Timestamp"
	CallbackSignatureHeader = "X-Channel-Signature"
	callbackMaxSkew         = 5 * time.Minute
)

// CallbackVerifier authenticates channel callbacks with per-channel HMAC secrets.
type CallbackVerifier struct {
	secrets map[string]string
	now     func() time.Time
}

// NewCallbackVerifier validates and copies the channel secret map.
func NewCallbackVerifier(secrets map[string]string) (*CallbackVerifier, error) {
	if len(secrets) == 0 {
		return nil, errors.New("deposit: at least one callback secret is required")
	}
	cleaned := make(map[string]string, len(secrets))
	for channelID, secret := range secrets {
		if strings.TrimSpace(channelID) == "" || strings.TrimSpace(secret) == "" {
			return nil, errors.New("deposit: callback channel and secret are required")
		}
		cleaned[channelID] = secret
	}
	return &CallbackVerifier{secrets: cleaned, now: time.Now}, nil
}

// SignCallback signs the exact request body for channel adapters and tests.
func SignCallback(secret string, at time.Time, body []byte) (timestamp, signature string) {
	timestamp = strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(timestamp))
	_, _ = mac.Write([]byte("."))
	_, _ = mac.Write(body)
	return timestamp, hex.EncodeToString(mac.Sum(nil))
}

// Verify rejects missing, malformed, stale or mismatched callback credentials.
func (v *CallbackVerifier) Verify(channelID, timestamp, signature string, body []byte) error {
	if v == nil {
		return errors.New("deposit: callback verifier is not configured")
	}
	secret, ok := v.secrets[channelID]
	if !ok {
		return errors.New("deposit: callback channel is not configured")
	}
	if timestamp == "" || signature == "" {
		return errors.New("deposit: callback timestamp and signature are required")
	}
	unix, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return errors.New("deposit: callback timestamp is invalid")
	}
	at := time.Unix(unix, 0)
	now := time.Now()
	if v.now != nil {
		now = v.now()
	}
	if at.Before(now.Add(-callbackMaxSkew)) || at.After(now.Add(callbackMaxSkew)) {
		return errors.New("deposit: callback timestamp is outside the allowed window")
	}
	expectedTimestamp, expectedSignature := SignCallback(secret, at, body)
	if timestamp != expectedTimestamp || !hmac.Equal([]byte(signature), []byte(expectedSignature)) {
		return errors.New("deposit: callback signature is invalid")
	}
	return nil
}

// ParseCallbackSecrets parses the DEPOSIT_CALLBACK_SECRETS JSON object.
func ParseCallbackSecrets(raw string) (map[string]string, error) {
	cleaned := make(map[string]string)
	if strings.TrimSpace(raw) == "" {
		return cleaned, nil
	}
	if err := json.Unmarshal([]byte(raw), &cleaned); err != nil {
		return nil, fmt.Errorf("deposit: invalid callback secrets: %w", err)
	}
	return cleaned, nil
}

// VerifyRequest verifies a callback HTTP request and restores its body.
func (v *CallbackVerifier) VerifyRequest(r *http.Request, channelID string, body []byte) error {
	return v.Verify(channelID, r.Header.Get(CallbackTimestampHeader), r.Header.Get(CallbackSignatureHeader), body)
}
