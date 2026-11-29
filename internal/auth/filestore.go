package auth

import (
	"context"
	"io"
	"strings"
	"time"
)

// KYCFileStore stores KYC documents by tenant, user and content hash.
type KYCFileStore interface {
	Save(ctx context.Context, tenantID, userID, kind string, data []byte, mime string) (path string, err error)
	Open(ctx context.Context, path string) (io.ReadCloser, error)
	Delete(ctx context.Context, path string) error
	Stat(ctx context.Context, path string) (int64, error)
}

// KYCFileLister is optionally implemented by stores that support orphan GC.
type KYCFileLister interface {
	List(ctx context.Context) ([]KYCFileInfo, error)
}

type KYCFileInfo struct {
	Path    string
	Size    int64
	ModTime time.Time
}

// parseKYCPath accepts only the relative path shape emitted by Save.
func parseKYCPath(path string) (tenantID, userID, digest string, err error) {
	if path == "" || strings.Contains(path, `\`) || strings.HasPrefix(path, "/") {
		return "", "", "", ErrInvalidKYCDocument
	}
	parts := strings.Split(path, "/")
	if len(parts) != 3 || !validKYCPathSegment(parts[0]) || !validKYCPathSegment(parts[1]) || !validKYCHash(parts[2]) {
		return "", "", "", ErrInvalidKYCDocument
	}
	return parts[0], parts[1], parts[2], nil
}

func validKYCHash(value string) bool {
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
