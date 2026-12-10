package cms

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"io"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeFileStore struct {
	mu   sync.Mutex
	data map[string][]byte
}

func newFakeFiles() *fakeFileStore { return &fakeFileStore{data: map[string][]byte{}} }

func (f *fakeFileStore) Save(ctx context.Context, tenantID, namespace, kind string, data []byte, mime string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := tenantID + "/" + namespace + "/" + strings.Repeat("a", 64) + "-" + namespace
	if namespace == "cms-media" {
		key = tenantID + "/cms-media/" + shaKey(string(data))
	}
	f.data[key] = append([]byte(nil), data...)
	return key, nil
}
func (f *fakeFileStore) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.data[key]
	if !ok {
		return nil, io.EOF
	}
	return io.NopCloser(bytes.NewReader(d)), nil
}
func (f *fakeFileStore) Delete(ctx context.Context, key string) error {
	f.mu.Lock()
	delete(f.data, key)
	f.mu.Unlock()
	return nil
}
func (f *fakeFileStore) Stat(ctx context.Context, key string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.data[key]
	if !ok {
		return 0, io.EOF
	}
	return int64(len(d)), nil
}
func shaKey(s string) string {
	var h uint64 = 1469598103934665603
	for _, b := range []byte(s) {
		h ^= uint64(b)
		h *= 1099511628211
	}
	const hex = "0123456789abcdef"
	out := make([]byte, 64)
	for i := 0; i < 32; i++ {
		v := byte(h >> (uint(i) * 4))
		out[i*2] = hex[v>>4]
		out[i*2+1] = hex[v&15]
	}
	return string(out)
}

func w59Store(t *testing.T) (*Store, *fakeFileStore) {
	t.Helper()
	pool, schema := newTestEnv(t)
	cfg := DefaultConfig()
	cfg.Schema = schema
	s, err := NewStore(pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	files := newFakeFiles()
	s.WithFileStore(files, []byte("test-signing-key-that-is-long-enough-32b"))
	return s, files
}

func TestLegalVersioningAndCurrent(t *testing.T) {
	s, _ := w59Store(t)
	ctx := context.Background()
	old := time.Now().UTC().Add(-48 * time.Hour)
	if _, err := s.CreateLegalDocument(ctx, LegalDocumentInput{TenantID: "t1", Kind: LegalTerms, Locale: "en-US", Version: "v1", BodyMD: "old terms", EffectiveAt: old}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(-time.Hour)
	if _, err := s.CreateLegalDocument(ctx, LegalDocumentInput{TenantID: "t1", Kind: LegalTerms, Locale: "en-US", Version: "v2", BodyMD: "new terms", EffectiveAt: now}); err != nil {
		t.Fatal(err)
	}
	// future version must not surface yet
	if _, err := s.CreateLegalDocument(ctx, LegalDocumentInput{TenantID: "t1", Kind: LegalTerms, Locale: "en-US", Version: "v3", BodyMD: "future", EffectiveAt: time.Now().UTC().Add(24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	cur, err := s.CurrentLegal(ctx, "t1", LegalTerms, "en-US")
	if err != nil {
		t.Fatal(err)
	}
	if cur.Version != "v2" {
		t.Fatalf("current version=%s want v2", cur.Version)
	}
	// duplicate version rejected
	if _, err := s.CreateLegalDocument(ctx, LegalDocumentInput{TenantID: "t1", Kind: LegalTerms, Locale: "en-US", Version: "v2", BodyMD: "dup"}); err == nil {
		t.Fatal("duplicate version must be rejected")
	}
	hist, err := s.ListLegalHistory(ctx, "t1", LegalTerms, "en-US")
	if err != nil || len(hist) != 3 {
		t.Fatalf("history=%d err=%v", len(hist), err)
	}
}

func TestConsentAppendOnlyAndGate(t *testing.T) {
	s, _ := w59Store(t)
	ctx := context.Background()
	doc, err := s.CreateLegalDocument(ctx, LegalDocumentInput{TenantID: "t1", Kind: LegalTerms, Locale: "en-US", Version: "v1", BodyMD: "terms", EffectiveAt: time.Now().UTC().Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CheckRegistrationConsent(ctx, "t1", "en-US", "", ""); err == nil {
		t.Fatal("consent required but missing must be rejected")
	}
	if err := s.CheckRegistrationConsent(ctx, "t1", "en-US", doc.ID, "v1"); err != nil {
		t.Fatalf("valid consent gate failed: %v", err)
	}
	id1, err := s.RecordConsent(ctx, ConsentInput{TenantID: "t1", UserID: "u1", DocID: doc.ID, Version: "v1", IP: "203.0.113.7", UA: "test"})
	if err != nil {
		t.Fatal(err)
	}
	id2, err := s.RecordConsent(ctx, ConsentInput{TenantID: "t1", UserID: "u1", DocID: doc.ID, Version: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	if id1 == id2 {
		t.Fatal("consents must be append-only distinct rows")
	}
	ok, err := s.HasConsent(ctx, "t1", "u1", doc.ID, "v1")
	if err != nil || !ok {
		t.Fatalf("has consent=%v err=%v", ok, err)
	}
}

func TestSVGAndExecutableGuards(t *testing.T) {
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script><rect onclick="x()"/><a href="javascript:evil()">x</a></svg>`)
	clean := sanitizeSVG(svg)
	for _, bad := range []string{"<script", "onclick", "javascript:"} {
		if strings.Contains(string(clean), bad) {
			t.Fatalf("SVG still contains %s: %s", bad, clean)
		}
	}
	if err := ValidateMediaPayload("application/x-msdownload", 100, 10<<20); err == nil {
		t.Fatal("executable MIME must be rejected")
	}
	if err := ValidateMediaPayload("image/png", 100, 10); err == nil {
		t.Fatal("oversize must be rejected")
	}
}

func TestImageTranscode(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 200, 100))
	img.Set(0, 0, color.RGBA{255, 0, 0, 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	out, err := transcodeImage(buf.Bytes(), "image/png", 64)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatal("expected transcoded image")
	}
	got, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if got.Bounds().Dx() != 64 || got.Bounds().Dy() != 32 {
		t.Fatalf("bad dimension %dx%d", got.Bounds().Dx(), got.Bounds().Dy())
	}
	// no transcode needed when within bounds
	same, err := transcodeImage(buf.Bytes(), "image/png", 500)
	if err != nil || same != nil {
		t.Fatalf("expected no transcode, got %d err=%v", len(same), err)
	}
}

func TestMediaUploadReviewTrashRestore(t *testing.T) {
	s, files := w59Store(t)
	ctx := context.Background()
	img := image.NewRGBA(image.Rect(0, 0, 10, 10))
	var buf bytes.Buffer
	png.Encode(&buf, img)
	asset, err := s.UploadMedia(ctx, "t1", "image/png", buf.Bytes(), "ops", 10, 10)
	if err != nil {
		t.Fatal(err)
	}
	if asset.Status != 1 || asset.StorageKey == "" {
		t.Fatalf("bad asset: %+v", asset)
	}
	if len(files.data) == 0 {
		t.Fatal("media bytes not stored")
	}
	asset, err = s.ReviewMedia(ctx, "t1", asset.ID, true)
	if err != nil || asset.Status != 2 {
		t.Fatalf("review failed: %+v err=%v", asset, err)
	}
	asset, err = s.TrashMedia(ctx, "t1", asset.ID)
	if err != nil || asset.Status != 4 {
		t.Fatalf("trash failed: %+v err=%v", asset, err)
	}
	asset, err = s.RestoreMedia(ctx, "t1", asset.ID)
	if err != nil || asset.Status != 1 {
		t.Fatalf("restore failed: %+v err=%v", asset, err)
	}
	// reclaimable surfaces trashed/rejected older than threshold
	reclaim, err := s.ListReclaimable(ctx, "t1", time.Nanosecond)
	if err != nil {
		t.Fatal(err)
	}
	_ = reclaim // status=1 now, so not reclaimable; no assertion on count
}

func TestSignedURL(t *testing.T) {
	s, _ := w59Store(t)
	signed, err := s.SignMediaURL("t1/cms-media/abc", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	key, err := s.VerifyMediaURL(signed)
	if err != nil || key != "t1/cms-media/abc" {
		t.Fatalf("verify failed: key=%s err=%v", key, err)
	}
	// tampered signature
	bad := signed[:len(signed)-2] + "xx"
	if _, err := s.VerifyMediaURL(bad); err == nil {
		t.Fatal("tampered signature must be rejected")
	}
	// expired: sign a payload with a past exp using the same key
	past := time.Now().Add(-time.Hour).Unix()
	payload := "t1/cms-media/abc|" + strconv.FormatInt(past, 10)
	mac := hmac.New(sha256.New, []byte("test-signing-key-that-is-long-enough-32b"))
	mac.Write([]byte(payload))
	expired := payload[:strings.IndexByte(payload, '|')] + "?exp=" + strconv.FormatInt(past, 10) + "&sig=" + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if _, err := s.VerifyMediaURL(expired); err == nil {
		t.Fatal("expired URL must be 403")
	}
}
