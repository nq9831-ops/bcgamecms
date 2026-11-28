// Package cryptox provides versioned AES-256-GCM field encryption for PII at
// rest. Ciphertexts carry their key version as a "vN:" prefix so a keyring can
// hold several generations at once: new writes use the primary version while
// older versions stay readable until a background re-encryption completes
// (see 04_通信加密与密钥体系.md §5).
package cryptox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

// DefaultKeysEnv is the environment variable NewFromEnv reads by default.
const DefaultKeysEnv = "PII_ENCRYPTION_KEYS"

var (
	// ErrInvalidKeys reports a malformed or incomplete keyring definition.
	ErrInvalidKeys = errors.New("cryptox: invalid keyring")
	// ErrInvalidCiphertext reports a ciphertext that does not match the
	// "vN:<nonce>:<ciphertext>" layout.
	ErrInvalidCiphertext = errors.New("cryptox: invalid ciphertext")
	// ErrUnknownVersion reports a ciphertext whose key version is not in the
	// keyring (e.g. the key was retired before the data was re-encrypted).
	ErrUnknownVersion = errors.New("cryptox: unknown key version")
	// ErrDecrypt reports an authentication failure: wrong key, tampered
	// ciphertext or truncated tag. Plaintext is never used as a fallback.
	ErrDecrypt = errors.New("cryptox: decrypt failed")
)

var versionRe = regexp.MustCompile(`^v[0-9]+$`)

// Keyring holds one AES-256 key per version. The primary version encrypts new
// values; every version can decrypt. Keys are 32 bytes (AES-256).
type Keyring struct {
	primary string
	keys    map[string][]byte
}

// New builds a keyring from version→key entries. The primary version must be
// present and every key must be exactly 32 bytes.
func New(primary string, keys map[string][]byte) (*Keyring, error) {
	if len(keys) == 0 {
		return nil, fmt.Errorf("%w: no keys", ErrInvalidKeys)
	}
	copied := make(map[string][]byte, len(keys))
	for version, key := range keys {
		if !versionRe.MatchString(version) {
			return nil, fmt.Errorf("%w: version %q must match v<number>", ErrInvalidKeys, version)
		}
		if len(key) != 32 {
			return nil, fmt.Errorf("%w: key %s must be 32 bytes, got %d", ErrInvalidKeys, version, len(key))
		}
		copied[version] = append([]byte(nil), key...)
	}
	if _, ok := copied[primary]; !ok {
		return nil, fmt.Errorf("%w: primary %s missing from key table", ErrInvalidKeys, primary)
	}
	return &Keyring{primary: primary, keys: copied}, nil
}

// NewFromEnv loads a keyring from an environment variable formatted as
// "v1:<base64-std-key>,v2:<base64-std-key>". The first entry becomes the
// primary (write) version; prepending a new version rotates writes while
// keeping old ciphertexts readable. The secret never belongs in git or a
// config file, only in the process environment/KMS injection.
func NewFromEnv(name string) (*Keyring, error) {
	raw := os.Getenv(name)
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("%w: env %s is empty", ErrInvalidKeys, name)
	}
	keys := make(map[string][]byte)
	primary := ""
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		version, encoded, ok := strings.Cut(entry, ":")
		if !ok || !versionRe.MatchString(version) {
			return nil, fmt.Errorf("%w: entry %q must be v<number>:<base64>", ErrInvalidKeys, entry)
		}
		key, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, fmt.Errorf("%w: key %s is not valid base64", ErrInvalidKeys, version)
		}
		if primary == "" {
			primary = version
		}
		keys[version] = key
	}
	return New(primary, keys)
}

// Primary returns the key version used for new encryptions.
func (k *Keyring) Primary() string { return k.primary }

// Encrypt seals plaintext with the primary key. The output format is
// "vN:<base64url nonce>:<base64url ciphertext||tag>".
func (k *Keyring) Encrypt(plaintext []byte) (string, error) {
	gcm, err := newGCM(k.keys[k.primary])
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("cryptox: nonce: %w", err)
	}
	sealed := gcm.Seal(nil, nonce, plaintext, nil)
	return k.primary + ":" +
		base64.RawURLEncoding.EncodeToString(nonce) + ":" +
		base64.RawURLEncoding.EncodeToString(sealed), nil
}

// EncryptString is Encrypt for text fields.
func (k *Keyring) EncryptString(plaintext string) (string, error) {
	return k.Encrypt([]byte(plaintext))
}

// Decrypt opens a ciphertext produced by Encrypt. It selects the key by the
// version prefix; there is deliberately no plaintext fallback.
func (k *Keyring) Decrypt(encoded string) ([]byte, error) {
	version, rest, ok := strings.Cut(encoded, ":")
	if !ok {
		return nil, ErrInvalidCiphertext
	}
	key, ok := k.keys[version]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownVersion, version)
	}
	noncePart, ctPart, ok := strings.Cut(rest, ":")
	if !ok {
		return nil, ErrInvalidCiphertext
	}
	nonce, err := base64.RawURLEncoding.DecodeString(noncePart)
	if err != nil {
		return nil, ErrInvalidCiphertext
	}
	sealed, err := base64.RawURLEncoding.DecodeString(ctPart)
	if err != nil {
		return nil, ErrInvalidCiphertext
	}
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	if len(nonce) != gcm.NonceSize() {
		return nil, ErrInvalidCiphertext
	}
	plaintext, err := gcm.Open(nil, nonce, sealed, nil)
	if err != nil {
		return nil, ErrDecrypt
	}
	return plaintext, nil
}

// DecryptString is Decrypt for text fields.
func (k *Keyring) DecryptString(encoded string) (string, error) {
	b, err := k.Decrypt(encoded)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidKeys, err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidKeys, err)
	}
	return gcm, nil
}
