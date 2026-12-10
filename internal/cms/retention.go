package cms

import (
	"context"
	"time"
)

// MediaReclaim marks an unreferenced media asset as trashed (soft delete)
// rather than physically deleting it, so误删 can be restored (CMS-034).
// A real GC job checks references before calling this; this service owns the
// trash lifecycle, not the reference analysis.
func (s *Store) TrashMedia(ctx context.Context, tenantID, id string) (MediaAsset, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE media_assets SET status=4 WHERE id=$1 AND tenant_id=$2 AND status<>4`, id, tenantID)
	if err != nil {
		return MediaAsset{}, err
	}
	if tag.RowsAffected() == 0 {
		return MediaAsset{}, &Violation{Code: "CMS_MEDIA_STATE_INVALID", HTTPStatus: 409}
	}
	return s.GetMedia(ctx, tenantID, id)
}

// RestoreMedia moves a trashed asset back to pending review (CMS-034).
func (s *Store) RestoreMedia(ctx context.Context, tenantID, id string) (MediaAsset, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE media_assets SET status=1 WHERE id=$1 AND tenant_id=$2 AND status=4`, id, tenantID)
	if err != nil {
		return MediaAsset{}, err
	}
	if tag.RowsAffected() == 0 {
		return MediaAsset{}, &Violation{Code: "CMS_MEDIA_NOT_TRASHED", HTTPStatus: 409}
	}
	return s.GetMedia(ctx, tenantID, id)
}

// ListReclaimable returns media trashed/rejected older than 30 days — GC
// candidates (CMS-034). The scheduler/controller owns physical deletion via
// filestore after a reference check; this query only surfaces candidates.
func (s *Store) ListReclaimable(ctx context.Context, tenantID string, olderThan time.Duration) ([]MediaAsset, error) {
	if olderThan <= 0 {
		olderThan = 30 * 24 * time.Hour
	}
	cutoff := time.Now().Add(-olderThan)
	rows, err := s.pool.Query(ctx, `SELECT id,tenant_id,kind,mime,size_bytes,width,height,checksum,storage_key,cdn_url,status,uploaded_by,created_at
		FROM media_assets WHERE tenant_id=$1 AND status IN (3,4) AND created_at < $2 ORDER BY created_at`, tenantID, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MediaAsset
	for rows.Next() {
		var m MediaAsset
		if err := rows.Scan(&m.ID, &m.TenantID, &m.Kind, &m.Mime, &m.SizeBytes, &m.Width, &m.Height, &m.Checksum,
			&m.StorageKey, &m.CDNURL, &m.Status, &m.UploadedBy, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if out == nil {
		out = []MediaAsset{}
	}
	return out, rows.Err()
}
