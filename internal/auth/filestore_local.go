//go:build unix

package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	kycDirectoryFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	kycFileFlags      = unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
)

// LocalKYCFileStore stores private KYC files beneath a configured directory.
type LocalKYCFileStore struct {
	root string
}

var _ KYCFileStore = (*LocalKYCFileStore)(nil)
var _ KYCFileLister = (*LocalKYCFileStore)(nil)

func NewLocalKYCFileStore(root string) (*LocalKYCFileStore, error) {
	if strings.TrimSpace(root) == "" {
		return nil, ErrKYCFileNotConfigured
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("auth: kyc files directory: %w", err)
	}
	fd, err := openKYCRootDirectory(absolute)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	if err := unix.Fchmod(fd, 0o700); err != nil {
		return nil, fmt.Errorf("auth: secure kyc files directory: %w", err)
	}
	return &LocalKYCFileStore{root: absolute}, nil
}

func (s *LocalKYCFileStore) Save(ctx context.Context, tenantID, userID, kind string, data []byte, mime string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(data) > maxKYCDocumentBytes {
		return "", ErrKYCDocumentTooLarge
	}
	if !validKYCPathSegment(tenantID) || !validKYCPathSegment(userID) {
		return "", ErrInvalidKYCDocument
	}
	rootFD, err := s.openRoot()
	if err != nil {
		return "", err
	}
	defer unix.Close(rootFD)
	tenantFD, err := openKYCDirectory(rootFD, tenantID, true)
	if err != nil {
		return "", err
	}
	defer unix.Close(tenantFD)
	userFD, err := openKYCDirectory(tenantFD, userID, true)
	if err != nil {
		return "", err
	}
	defer unix.Close(userFD)
	if err := ctx.Err(); err != nil {
		return "", err
	}

	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	fd, temporary, err := createKYCTemporaryFile(userFD)
	if err != nil {
		return "", fmt.Errorf("auth: create kyc temporary file: %w", err)
	}
	defer func() {
		if fd >= 0 {
			unix.Close(fd)
		}
		unix.Unlinkat(userFD, temporary, 0)
	}()
	if err := unix.Fchmod(fd, 0o600); err != nil {
		return "", fmt.Errorf("auth: secure kyc temporary file: %w", err)
	}
	file := os.NewFile(uintptr(fd), ".kyc-temp")
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	fd = -1
	if writeErr != nil {
		return "", fmt.Errorf("auth: write kyc document: %w", writeErr)
	}
	if closeErr != nil {
		return "", fmt.Errorf("auth: close kyc document: %w", closeErr)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := unix.Renameat(userFD, temporary, userFD, digest); err != nil {
		return "", fmt.Errorf("auth: publish kyc document: %w", err)
	}
	return tenantID + "/" + userID + "/" + digest, nil
}

func (s *LocalKYCFileStore) Open(ctx context.Context, path string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	userFD, digest, err := s.openParent(path)
	if err != nil {
		return nil, err
	}
	defer unix.Close(userFD)
	fd, err := unix.Openat(userFD, digest, unix.O_RDONLY|kycFileFlags, 0)
	if err != nil {
		return nil, classifyKYCPathError(err)
	}
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil {
		unix.Close(fd)
		return nil, err
	}
	if info.Mode&unix.S_IFMT != unix.S_IFREG {
		unix.Close(fd)
		return nil, ErrInvalidKYCDocument
	}
	return os.NewFile(uintptr(fd), digest), nil
}

func (s *LocalKYCFileStore) Delete(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	userFD, digest, err := s.openParent(path)
	if err != nil {
		return err
	}
	defer unix.Close(userFD)
	var info unix.Stat_t
	if err := unix.Fstatat(userFD, digest, &info, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return classifyKYCPathError(err)
	}
	if info.Mode&unix.S_IFMT != unix.S_IFREG {
		return ErrInvalidKYCDocument
	}
	// Never use AT_REMOVEDIR: a racing directory must not be removed.
	if err := unix.Unlinkat(userFD, digest, 0); err != nil {
		return classifyKYCPathError(err)
	}
	return nil
}

func (s *LocalKYCFileStore) Stat(ctx context.Context, path string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	userFD, digest, err := s.openParent(path)
	if err != nil {
		return 0, err
	}
	defer unix.Close(userFD)
	var info unix.Stat_t
	if err := unix.Fstatat(userFD, digest, &info, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return 0, classifyKYCPathError(err)
	}
	if info.Mode&unix.S_IFMT != unix.S_IFREG {
		return 0, ErrInvalidKYCDocument
	}
	return info.Size, nil
}

// List only enumerates valid regular files; it never follows links or deletes.
func (s *LocalKYCFileStore) List(ctx context.Context) ([]KYCFileInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rootFD, err := s.openRoot()
	if err != nil {
		return nil, err
	}
	defer unix.Close(rootFD)
	var files []KYCFileInfo
	if err := listKYCDirectory(ctx, rootFD, "", 0, &files); err != nil {
		return nil, err
	}
	return files, nil
}

// normalizeStoredPath adapts a persisted DB path to Save's relative path shape.
// Absolute compatibility is deliberately confined to this Store-boundary helper.
func (s *LocalKYCFileStore) normalizeStoredPath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		if _, _, _, err := parseKYCPath(path); err != nil {
			return "", err
		}
		return path, nil
	}
	if s == nil || s.root == "" || filepath.Clean(path) != path {
		return "", ErrInvalidKYCDocument
	}
	relative, err := filepath.Rel(s.root, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", ErrInvalidKYCDocument
	}
	relative = filepath.ToSlash(relative)
	if _, _, _, err := parseKYCPath(relative); err != nil {
		return "", err
	}
	return relative, nil
}

func (s *LocalKYCFileStore) openRoot() (int, error) {
	if s == nil || s.root == "" {
		return -1, ErrKYCFileNotConfigured
	}
	fd, err := unix.Open(s.root, kycDirectoryFlags, 0)
	if err != nil {
		return -1, classifyKYCPathError(err)
	}
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil {
		unix.Close(fd)
		return -1, err
	}
	if info.Mode&unix.S_IFMT != unix.S_IFDIR {
		unix.Close(fd)
		return -1, ErrInvalidKYCDocument
	}
	return fd, nil
}

func (s *LocalKYCFileStore) openParent(path string) (int, string, error) {
	tenantID, userID, digest, err := parseKYCPath(path)
	if err != nil {
		return -1, "", err
	}
	rootFD, err := s.openRoot()
	if err != nil {
		return -1, "", err
	}
	defer unix.Close(rootFD)
	tenantFD, err := openKYCDirectory(rootFD, tenantID, false)
	if err != nil {
		return -1, "", err
	}
	defer unix.Close(tenantFD)
	userFD, err := openKYCDirectory(tenantFD, userID, false)
	if err != nil {
		return -1, "", err
	}
	return userFD, digest, nil
}

func openKYCRootDirectory(path string) (int, error) {
	fd, err := unix.Open(path, kycDirectoryFlags, 0)
	if err == nil {
		return fd, nil
	}
	if !errors.Is(err, unix.ENOENT) {
		return -1, classifyKYCPathError(err)
	}
	parent := filepath.Dir(path)
	if parent == path {
		return -1, err
	}
	parentFD, err := openKYCRootDirectory(parent)
	if err != nil {
		return -1, err
	}
	defer unix.Close(parentFD)
	created := false
	if err := unix.Mkdirat(parentFD, filepath.Base(path), 0o700); err != nil {
		if !errors.Is(err, unix.EEXIST) {
			return -1, fmt.Errorf("auth: create kyc files directory: %w", err)
		}
	} else {
		created = true
	}
	fd, err = unix.Openat(parentFD, filepath.Base(path), kycDirectoryFlags, 0)
	if err != nil {
		return -1, classifyKYCPathError(err)
	}
	if created {
		if err := unix.Fchmod(fd, 0o700); err != nil {
			unix.Close(fd)
			return -1, fmt.Errorf("auth: secure kyc files directory: %w", err)
		}
	}
	return fd, nil
}

func openKYCDirectory(parentFD int, name string, create bool) (int, error) {
	if create {
		if err := unix.Mkdirat(parentFD, name, 0o700); err != nil {
			if !errors.Is(err, unix.EEXIST) {
				return -1, fmt.Errorf("auth: create kyc directory: %w", err)
			}
		}
	}
	fd, err := unix.Openat(parentFD, name, kycDirectoryFlags, 0)
	if err != nil {
		return -1, classifyKYCPathError(err)
	}
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil {
		unix.Close(fd)
		return -1, err
	}
	if info.Mode&unix.S_IFMT != unix.S_IFDIR {
		unix.Close(fd)
		return -1, ErrInvalidKYCDocument
	}
	if create {
		if err := unix.Fchmod(fd, 0o700); err != nil {
			unix.Close(fd)
			return -1, fmt.Errorf("auth: secure kyc directory: %w", err)
		}
	}
	return fd, nil
}

func createKYCTemporaryFile(parentFD int) (int, string, error) {
	for attempt := 0; attempt < 10; attempt++ {
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			return -1, "", err
		}
		name := ".kyc-" + hex.EncodeToString(random[:])
		fd, err := unix.Openat(parentFD, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|kycFileFlags, 0o600)
		if errors.Is(err, unix.EEXIST) {
			continue
		}
		if err != nil {
			return -1, "", err
		}
		return fd, name, nil
	}
	return -1, "", fmt.Errorf("auth: kyc temporary filename collision")
}

func listKYCDirectory(ctx context.Context, fd int, prefix string, depth int, files *[]KYCFileInfo) error {
	entries, err := readKYCDirectory(fd)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth < 2 && !validKYCPathSegment(entry.Name()) || depth == 2 && !validKYCHash(entry.Name()) {
			continue
		}
		var info unix.Stat_t
		if err := unix.Fstatat(fd, entry.Name(), &info, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			if errors.Is(err, unix.ENOENT) {
				continue
			}
			return err
		}
		path := prefix + entry.Name()
		if depth < 2 {
			if info.Mode&unix.S_IFMT != unix.S_IFDIR {
				continue
			}
			childFD, err := openKYCDirectory(fd, entry.Name(), false)
			if err != nil {
				if errors.Is(err, ErrInvalidKYCDocument) || errors.Is(err, unix.ENOENT) {
					continue
				}
				return err
			}
			err = listKYCDirectory(ctx, childFD, path+"/", depth+1, files)
			unix.Close(childFD)
			if err != nil {
				return err
			}
			continue
		}
		if info.Mode&unix.S_IFMT != unix.S_IFREG {
			continue
		}
		*files = append(*files, KYCFileInfo{Path: path, Size: info.Size, ModTime: time.Unix(info.Mtim.Unix())})
	}
	return nil
}

func readKYCDirectory(fd int) ([]os.DirEntry, error) {
	duplicate, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD, 0)
	if err != nil {
		return nil, err
	}
	unix.CloseOnExec(duplicate)
	file := os.NewFile(uintptr(duplicate), "kyc-directory")
	defer file.Close()
	return file.ReadDir(-1)
}

func classifyKYCPathError(err error) error {
	if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.EISDIR) {
		return fmt.Errorf("%w: %v", ErrInvalidKYCDocument, err)
	}
	return err
}
