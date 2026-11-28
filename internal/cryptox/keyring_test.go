package cryptox

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func testKeys() map[string][]byte {
	return map[string][]byte{
		"v1": bytes.Repeat([]byte{0x11}, 32),
		"v2": bytes.Repeat([]byte{0x22}, 32),
	}
}

func mustKeyring(t *testing.T, primary string) *Keyring {
	t.Helper()
	k, err := New(primary, testKeys())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return k
}

func TestEncryptDecryptRoundTrip(t *testing.T) {
	k := mustKeyring(t, "v1")
	plaintext := "13800138000"
	enc, err := k.EncryptString(plaintext)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if strings.Contains(enc, plaintext) {
		t.Fatal("ciphertext must not contain plaintext")
	}
	if !strings.HasPrefix(enc, "v1:") {
		t.Fatalf("ciphertext prefix = %q, want v1:", enc[:min(len(enc), 8)])
	}
	got, err := k.DecryptString(enc)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	if got != plaintext {
		t.Fatalf("round trip = %q, want %q", got, plaintext)
	}
}

func TestEncryptUsesRandomNonce(t *testing.T) {
	k := mustKeyring(t, "v1")
	a, err := k.EncryptString("same-value")
	if err != nil {
		t.Fatalf("encrypt a: %v", err)
	}
	b, err := k.EncryptString("same-value")
	if err != nil {
		t.Fatalf("encrypt b: %v", err)
	}
	if a == b {
		t.Fatal("two encryptions of the same plaintext must differ (random nonce)")
	}
	for _, enc := range []string{a, b} {
		got, err := k.DecryptString(enc)
		if err != nil || got != "same-value" {
			t.Fatalf("decrypt(%q) = %q, %v", enc, got, err)
		}
	}
}

func TestDecryptTamperedCiphertext(t *testing.T) {
	k := mustKeyring(t, "v1")
	enc, err := k.EncryptString("110101199001011234")
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	// Flip a byte in the ciphertext part (last segment).
	parts := strings.Split(enc, ":")
	raw, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("decode ct: %v", err)
	}
	raw[0] ^= 0xff
	tampered := parts[0] + ":" + parts[1] + ":" + base64.RawURLEncoding.EncodeToString(raw)
	if _, err := k.Decrypt(tampered); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("tampered ciphertext error = %v, want ErrDecrypt", err)
	}
}

func TestDecryptWrongKey(t *testing.T) {
	k1 := mustKeyring(t, "v1")
	enc, err := k1.EncryptString("secret-value")
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	other, err := New("v1", map[string][]byte{"v1": bytes.Repeat([]byte{0x99}, 32)})
	if err != nil {
		t.Fatalf("New other: %v", err)
	}
	if _, err := other.Decrypt(enc); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("wrong key error = %v, want ErrDecrypt", err)
	}
}

func TestKeyRotationDecryptsOldVersions(t *testing.T) {
	old := mustKeyring(t, "v1")
	legacyCipher, err := old.EncryptString("legacy-pii")
	if err != nil {
		t.Fatalf("encrypt v1: %v", err)
	}

	rotated := mustKeyring(t, "v2")
	freshCipher, err := rotated.EncryptString("fresh-pii")
	if err != nil {
		t.Fatalf("encrypt v2: %v", err)
	}
	if !strings.HasPrefix(freshCipher, "v2:") {
		t.Fatalf("new writes must use primary version, got %q", freshCipher[:3])
	}

	// v2-primary keyring still decrypts v1-era data.
	got, err := rotated.DecryptString(legacyCipher)
	if err != nil || got != "legacy-pii" {
		t.Fatalf("rotated decrypt legacy = %q, %v", got, err)
	}
	if got, err := rotated.DecryptString(freshCipher); err != nil || got != "fresh-pii" {
		t.Fatalf("rotated decrypt fresh = %q, %v", got, err)
	}

	// A keyring that dropped v1 can no longer read legacy data.
	v2only, err := New("v2", map[string][]byte{"v2": bytes.Repeat([]byte{0x22}, 32)})
	if err != nil {
		t.Fatalf("New v2only: %v", err)
	}
	if _, err := v2only.Decrypt(legacyCipher); !errors.Is(err, ErrUnknownVersion) {
		t.Fatalf("dropped version error = %v, want ErrUnknownVersion", err)
	}
}

func TestDecryptMalformedInput(t *testing.T) {
	k := mustKeyring(t, "v1")
	cases := []string{
		"",
		"not-a-ciphertext",
		"v1:onlyonepart",
		"v1:!!!!:!!!!",
		"v1:" + base64.RawURLEncoding.EncodeToString([]byte("short")) + ":" + base64.RawURLEncoding.EncodeToString([]byte("ct")),
	}
	for _, enc := range cases {
		if _, err := k.Decrypt(enc); !errors.Is(err, ErrInvalidCiphertext) {
			t.Fatalf("Decrypt(%q) error = %v, want ErrInvalidCiphertext", enc, err)
		}
	}
}

func TestNewRejectsBadKeyring(t *testing.T) {
	if _, err := New("v1", nil); !errors.Is(err, ErrInvalidKeys) {
		t.Fatalf("empty keys error = %v, want ErrInvalidKeys", err)
	}
	if _, err := New("v9", testKeys()); !errors.Is(err, ErrInvalidKeys) {
		t.Fatalf("missing primary error = %v, want ErrInvalidKeys", err)
	}
	if _, err := New("v1", map[string][]byte{"v1": []byte("short")}); !errors.Is(err, ErrInvalidKeys) {
		t.Fatalf("short key error = %v, want ErrInvalidKeys", err)
	}
	if _, err := New("1", map[string][]byte{"1": bytes.Repeat([]byte{1}, 32)}); !errors.Is(err, ErrInvalidKeys) {
		t.Fatalf("bad version name error = %v, want ErrInvalidKeys", err)
	}
}

func TestNewFromEnv(t *testing.T) {
	key1 := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x11}, 32))
	key2 := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x22}, 32))
	t.Setenv("TEST_CRYPTOX_KEYS", "v2:"+key2+", v1:"+key1)

	k, err := NewFromEnv("TEST_CRYPTOX_KEYS")
	if err != nil {
		t.Fatalf("NewFromEnv: %v", err)
	}
	if k.Primary() != "v2" {
		t.Fatalf("primary = %q, want first entry v2", k.Primary())
	}
	enc, err := k.EncryptString("hello")
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if !strings.HasPrefix(enc, "v2:") {
		t.Fatalf("cipher prefix = %q, want v2:", enc)
	}
	if got, err := k.DecryptString(enc); err != nil || got != "hello" {
		t.Fatalf("decrypt = %q, %v", got, err)
	}
}

func TestNewFromEnvErrors(t *testing.T) {
	t.Setenv("TEST_CRYPTOX_EMPTY", "")
	if _, err := NewFromEnv("TEST_CRYPTOX_EMPTY"); !errors.Is(err, ErrInvalidKeys) {
		t.Fatalf("empty env error = %v, want ErrInvalidKeys", err)
	}
	t.Setenv("TEST_CRYPTOX_BADKEY", "v1:not-base64!!")
	if _, err := NewFromEnv("TEST_CRYPTOX_BADKEY"); !errors.Is(err, ErrInvalidKeys) {
		t.Fatalf("bad base64 error = %v, want ErrInvalidKeys", err)
	}
	t.Setenv("TEST_CRYPTOX_SHORTKEY", "v1:"+base64.StdEncoding.EncodeToString([]byte("short")))
	if _, err := NewFromEnv("TEST_CRYPTOX_SHORTKEY"); !errors.Is(err, ErrInvalidKeys) {
		t.Fatalf("short key error = %v, want ErrInvalidKeys", err)
	}
	t.Setenv("TEST_CRYPTOX_NOVERSION", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32)))
	if _, err := NewFromEnv("TEST_CRYPTOX_NOVERSION"); !errors.Is(err, ErrInvalidKeys) {
		t.Fatalf("missing version error = %v, want ErrInvalidKeys", err)
	}
}
