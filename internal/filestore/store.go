package filestore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"
)

type FileInfo struct {
	Key     string
	Size    int64
	ModTime time.Time
}

type Store interface {
	Save(ctx context.Context, tenantID, namespace, kind string, data []byte, mime string) (string, error)
	Open(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
	Stat(ctx context.Context, key string) (int64, error)
	List(ctx context.Context) ([]FileInfo, error)
}

var (
	ErrInvalidKey = errors.New("filestore: invalid key")
	ErrTooLarge   = errors.New("filestore: payload too large")
	segmentRE     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

func buildKey(tenantID, namespace string, data []byte) (string, error) {
	if !validSegment(tenantID) || !validSegment(namespace) {
		return "", ErrInvalidKey
	}
	digest := sha256.Sum256(data)
	return tenantID + "/" + namespace + "/" + hex.EncodeToString(digest[:]), nil
}

func validSegment(value string) bool {
	return value != "" && value != "." && value != ".." && segmentRE.MatchString(value)
}

// ValidateKey reports whether key is a safe content-addressed storage key.
// Callers that remove database rows before physically deleting a file must
// validate first so an invalid key cannot orphan metadata silently.
func ValidateKey(key string) bool {
	_, _, _, err := parseKey(key)
	return err == nil
}

func parseKey(key string) (tenantID, namespace, digest string, err error) {
	if key == "" || strings.Contains(key, `\`) || strings.HasPrefix(key, "/") {
		return "", "", "", ErrInvalidKey
	}
	parts := strings.Split(key, "/")
	if len(parts) != 3 || !validSegment(parts[0]) || !validSegment(parts[1]) || !validDigest(parts[2]) {
		return "", "", "", ErrInvalidKey
	}
	return parts[0], parts[1], parts[2], nil
}

func validDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, char := range value {
		if char >= '0' && char <= '9' || char >= 'a' && char <= 'f' {
			continue
		}
		return false
	}
	return true
}
