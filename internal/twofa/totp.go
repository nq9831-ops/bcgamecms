// Package twofa implements RFC 6238 TOTP (SHA1, 6 digits, 30-second period)
// with a ±1 step acceptance window and optional replay rejection. Only the Go
// standard library is used; the shared secret is returned base32-encoded with
// no padding, the format every authenticator app expects.
package twofa

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"strings"
	"time"
)

const (
	// Digits is the number of decimal digits in a generated code.
	Digits = 6
	// Period is the TOTP time step.
	Period = 30 * time.Second
	// window is the number of steps accepted on each side of "now".
	window = 1
	// secretBytes is the recommended 160-bit secret size (RFC 4226 §4).
	secretBytes = 20
)

// ErrInvalidSecret reports a secret that is not valid unpadded base32.
var ErrInvalidSecret = errors.New("twofa: invalid secret")

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// GenerateSecret returns a fresh random 160-bit secret as unpadded base32.
func GenerateSecret() (string, error) {
	b := make([]byte, secretBytes)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "", fmt.Errorf("twofa: secret: %w", err)
	}
	return b32.EncodeToString(b), nil
}

// GenerateCode returns the 6-digit code for secret at time at.
func GenerateCode(secret string, at time.Time) (string, error) {
	key, err := decodeSecret(secret)
	if err != nil {
		return "", err
	}
	return hotp(key, uint64(at.Unix()/int64(Period/time.Second))), nil
}

// Verify checks code against ±1 step of at and returns the matched time step.
func Verify(secret, code string, at time.Time) (int64, bool) {
	return verify(secret, code, at, math.MinInt64)
}

// VerifyUnused behaves like Verify but also rejects steps at or before
// lastUsedStep, preventing replay of a previously consumed code. Callers
// persist the returned step (e.g. in a database row) to make rejection
// durable across restarts.
func VerifyUnused(secret, code string, at time.Time, lastUsedStep int64) (int64, bool) {
	return verify(secret, code, at, lastUsedStep)
}

func verify(secret, code string, at time.Time, lastUsedStep int64) (int64, bool) {
	code = strings.TrimSpace(code)
	if len(code) != Digits {
		return 0, false
	}
	key, err := decodeSecret(secret)
	if err != nil {
		return 0, false
	}
	now := at.Unix() / int64(Period/time.Second)
	var matched int64
	found := false
	for delta := int64(-window); delta <= window; delta++ {
		step := now + delta
		if step <= lastUsedStep {
			continue
		}
		// Constant-time comparison over every candidate step.
		got := hotp(key, uint64(step))
		if subtle.ConstantTimeCompare([]byte(got), []byte(code)) == 1 && !found {
			matched = step
			found = true
		}
	}
	return matched, found
}

// ProvisioningURI returns the otpauth:// URI an authenticator app scans.
func ProvisioningURI(issuer, account, secret string) string {
	label := url.PathEscape(issuer) + ":" + url.PathEscape(account)
	params := url.Values{}
	params.Set("secret", secret)
	params.Set("issuer", issuer)
	params.Set("algorithm", "SHA1")
	params.Set("digits", fmt.Sprintf("%d", Digits))
	params.Set("period", fmt.Sprintf("%d", int(Period/time.Second)))
	return "otpauth://totp/" + label + "?" + params.Encode()
}

func decodeSecret(secret string) ([]byte, error) {
	normalized := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(secret), " ", ""))
	key, err := b32.DecodeString(normalized)
	if err != nil || len(key) == 0 {
		return nil, ErrInvalidSecret
	}
	return key, nil
}

func hotp(key []byte, counter uint64) string {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], counter)
	mac := hmac.New(sha1.New, key)
	mac.Write(buf[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	value := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	return fmt.Sprintf("%0*d", Digits, value%1_000_000)
}
