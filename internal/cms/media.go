package cms

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"
)

// UploadMedia validates, sanitizes/transcodes and stores media bytes (CMS-030~031).
// Returns metadata with storage_key pointing into the W0 filestore.
func (s *Store) UploadMedia(ctx context.Context, tenantID, mime string, data []byte, uploadedBy string, width, height int) (MediaAsset, error) {
	var asset MediaAsset
	if s.files == nil {
		return asset, &Violation{Code: "CMS_FILESTORE_UNAVAILABLE", HTTPStatus: 503, Detail: "filestore not configured"}
	}
	if tenantID == "" {
		return asset, &Violation{Code: "CMS_MEDIA_INVALID", HTTPStatus: 422, Detail: "tenant required"}
	}
	if err := ValidateMediaPayload(mime, int64(len(data)), s.cfg.MediaMaxBytes); err != nil {
		return asset, err
	}
	// MP4 container validation (CMS-031).
	if mime == "video/mp4" {
		if _, ok := parseVideoMeta(data); !ok {
			return asset, &Violation{Code: "CMS_MEDIA_TYPE_REJECTED", HTTPStatus: 422, Detail: "invalid mp4 container"}
		}
	}
	// SVG sanitization (CMS-030).
	if mime == "image/svg+xml" {
		data = sanitizeSVG(data)
	}
	// image transcode to a bounded size (CMS-031, stdlib only).
	thumbnail, err := transcodeImage(data, mime, 1024)
	if err != nil {
		return asset, fmt.Errorf("cms: transcode: %w", err)
	}

	kind := "image"
	if strings.HasPrefix(mime, "video/") {
		kind = "video"
	} else if mime == "image/svg+xml" {
		kind = "image"
	}
	key, err := s.files.Save(ctx, tenantID, "cms-media", kind, data, mime)
	if err != nil {
		return asset, fmt.Errorf("cms: save media: %w", err)
	}
	if thumbnail != nil {
		_, _ = s.files.Save(ctx, tenantID, "cms-media-thumb", kind, thumbnail, mime)
	}
	checksum := fmt.Sprintf("%x", sha256.Sum256(data))
	id := "media-" + ulid.Make().String()
	_, err = s.pool.Exec(ctx, `INSERT INTO media_assets
		(id,tenant_id,kind,mime,size_bytes,width,height,checksum,storage_key,status,uploaded_by)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		id, tenantID, kind, mime, len(data), nullableInt(width), nullableInt(height), checksum, key, 1, nullableString(uploadedBy))
	if err != nil {
		return asset, fmt.Errorf("cms: insert media: %w", err)
	}
	return s.GetMedia(ctx, tenantID, id)
}

func nullableInt(v int) any {
	if v <= 0 {
		return nil
	}
	return v
}

// MediaAsset is the stored media metadata row.
type MediaAsset struct {
	ID         string    `json:"id"`
	TenantID   string    `json:"tenant_id"`
	Kind       string    `json:"kind"`
	Mime       string    `json:"mime"`
	SizeBytes  int64     `json:"size_bytes"`
	Width      *int      `json:"width,omitempty"`
	Height     *int      `json:"height,omitempty"`
	Checksum   string    `json:"checksum"`
	StorageKey string    `json:"storage_key"`
	CDNURL     *string   `json:"cdn_url,omitempty"`
	Status     int16     `json:"status"`
	UploadedBy *string   `json:"uploaded_by,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

// GetMedia returns media metadata by id.
func (s *Store) GetMedia(ctx context.Context, tenantID, id string) (MediaAsset, error) {
	var m MediaAsset
	err := s.pool.QueryRow(ctx, `SELECT id,tenant_id,kind,mime,size_bytes,width,height,checksum,storage_key,cdn_url,status,uploaded_by,created_at
		FROM media_assets WHERE id=$1 AND tenant_id=$2`, id, tenantID).
		Scan(&m.ID, &m.TenantID, &m.Kind, &m.Mime, &m.SizeBytes, &m.Width, &m.Height, &m.Checksum,
			&m.StorageKey, &m.CDNURL, &m.Status, &m.UploadedBy, &m.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, &Violation{Code: "CMS_MEDIA_NOT_FOUND", HTTPStatus: 404}
	}
	return m, err
}

// MediaOwnedByTenant reports whether storageKey belongs to an active media
// asset of tenantID. Rejected (3) and trashed/reclaimable (4) assets must not
// be signed again, so they are excluded. Thumbnails are written by files.Save
// without a media_assets row and therefore never match here; this check is for
// the primary-asset signing endpoint only and must not be relaxed for them.
// A missing row is not an error: it simply means "not owned" (false, nil).
func (s *Store) MediaOwnedByTenant(ctx context.Context, tenantID, storageKey string) (bool, error) {
	var one int
	err := s.pool.QueryRow(ctx, `SELECT 1 FROM media_assets
		WHERE tenant_id=$1 AND storage_key=$2 AND status NOT IN (3,4) LIMIT 1`, tenantID, storageKey).
		Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// ReviewMedia approves (status 2) or rejects (status 3) uploaded media —
// manual review mode (CMS-033): no machine-moderation vendor.
func (s *Store) ReviewMedia(ctx context.Context, tenantID, id string, approve bool) (MediaAsset, error) {
	status := int16(3)
	if approve {
		status = 2
	}
	tag, err := s.pool.Exec(ctx, `UPDATE media_assets SET status=$1 WHERE id=$2 AND tenant_id=$3 AND status=1`, status, id, tenantID)
	if err != nil {
		return MediaAsset{}, err
	}
	if tag.RowsAffected() == 0 {
		return MediaAsset{}, &Violation{Code: "CMS_MEDIA_STATE_INVALID", HTTPStatus: 409, Detail: "media not pending review"}
	}
	return s.GetMedia(ctx, tenantID, id)
}

// SignMediaURL issues an HMAC-SHA256 signed access URL with expiry (CMS-032).
// Format: <storageKey>?exp=<unix>&sig=<base64url(hmac)>. Verification must use
// VerifyMediaURL at request time; expired signatures yield 403.
func (s *Store) SignMediaURL(storageKey string, ttl time.Duration) (string, error) {
	if len(s.signKey) == 0 {
		return "", &Violation{Code: "CMS_SIGN_KEY_UNAVAILABLE", HTTPStatus: 503}
	}
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	exp := time.Now().Add(ttl).Unix()
	payload := storageKey + "|" + strconv.FormatInt(exp, 10)
	mac := hmac.New(sha256.New, s.signKey)
	mac.Write([]byte(payload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return storageKey + "?exp=" + strconv.FormatInt(exp, 10) + "&sig=" + sig, nil
}

// VerifyMediaURL validates a signed URL; returns the storage key or an error.
func (s *Store) VerifyMediaURL(signed string) (string, error) {
	q := strings.IndexByte(signed, '?')
	if q < 0 {
		return "", &Violation{Code: "CMS_SIGN_INVALID", HTTPStatus: 403}
	}
	key := signed[:q]
	params := parseQuery(signed[q+1:])
	expStr, sig := params["exp"], params["sig"]
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return "", &Violation{Code: "CMS_SIGN_EXPIRED", HTTPStatus: 403}
	}
	payload := key + "|" + expStr
	mac := hmac.New(sha256.New, s.signKey)
	mac.Write([]byte(payload))
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(sig), []byte(want)) {
		return "", &Violation{Code: "CMS_SIGN_INVALID", HTTPStatus: 403}
	}
	return key, nil
}

func parseQuery(raw string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.Split(raw, "&") {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) == 2 {
			out[kv[0]] = kv[1]
		}
	}
	return out
}
