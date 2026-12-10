package cms

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"
)

// allowedBlockTypes is the component whitelist. Payloads are structured blocks,
// never raw HTML — this removes XSS at the source (no sanitizer dependency).
var allowedBlockTypes = map[string]bool{
	"text": true, "image": true, "button": true, "link": true,
	"heading": true, "list": true, "divider": true, "video": true, "spacer": true,
}

// validatePayload rejects raw HTML/script and any block outside the whitelist.
// It walks the block tree and checks component type + string fields for tags.
func validatePayload(raw json.RawMessage) error {
	if len(raw) == 0 {
		return &Violation{Code: "CMS_INVALID_PAYLOAD", HTTPStatus: 422, Detail: "payload is required"}
	}
	var doc struct {
		Blocks []map[string]any `json:"blocks"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return &Violation{Code: "CMS_INVALID_PAYLOAD", HTTPStatus: 422, Detail: "payload is not JSON"}
	}
	if len(doc.Blocks) == 0 {
		return &Violation{Code: "CMS_INVALID_PAYLOAD", HTTPStatus: 422, Detail: "payload has no blocks"}
	}
	var walk func(map[string]any) error
	walk = func(node map[string]any) error {
		if t, ok := node["type"].(string); ok && !allowedBlockTypes[t] {
			return &Violation{Code: "CMS_BLOCK_NOT_ALLOWED", HTTPStatus: 422, Detail: "block type " + t}
		}
		for _, v := range node {
			switch x := v.(type) {
			case string:
				if strings.Contains(x, "<script") || strings.Contains(x, "javascript:") || strings.Contains(x, "onerror=") || strings.Contains(x, "onclick=") {
					return &Violation{Code: "CMS_XSS_REJECTED", HTTPStatus: 422, Detail: "raw HTML/event handler in payload"}
				}
			case []any:
				for _, item := range x {
					if m, ok := item.(map[string]any); ok {
						if err := walk(m); err != nil {
							return err
						}
					}
				}
			}
		}
		return nil
	}
	for _, b := range doc.Blocks {
		if err := walk(b); err != nil {
			return err
		}
	}
	return nil
}

// CreateContent creates a DRAFT content item with its locale payloads (CMS-001~002/005).
func (s *Store) CreateContent(ctx context.Context, in ContentInput) (Content, error) {
	var zero Content
	if in.TenantID == "" || in.Type == "" || in.CreatedBy == "" {
		return zero, &Violation{Code: "CMS_INVALID_CONTENT", HTTPStatus: 422, Detail: "tenant, type and created_by are required"}
	}
	if !contentTypeValid(in.Type) {
		return zero, &Violation{Code: "CMS_INVALID_TYPE", HTTPStatus: 422, Detail: "invalid content type"}
	}
	if len(in.Locales) == 0 {
		return zero, &Violation{Code: "CMS_LOCALE_REQUIRED", HTTPStatus: 422, Detail: "at least one locale payload is required"}
	}
	for _, payload := range in.Locales {
		if err := validatePayload(payload); err != nil {
			return zero, err
		}
	}
	if len(in.Audience) == 0 {
		in.Audience = json.RawMessage(`{}`)
	}
	if len(in.Schedule) == 0 {
		in.Schedule = json.RawMessage(`{}`)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return zero, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	id := "content-" + ulid.Make().String()
	if in.Priority == 0 {
		in.Priority = 100
	}
	if in.Weight == 0 {
		in.Weight = 100
	}
	if _, err := tx.Exec(ctx, `INSERT INTO content_items
		(id,tenant_id,type,slot,status,priority,weight,audience,schedule,current_version,created_by)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8::jsonb,$9::jsonb,1,$10)`,
		id, in.TenantID, in.Type, nullableString(in.Slot), ContentDraft, in.Priority, in.Weight,
		string(in.Audience), string(in.Schedule), in.CreatedBy); err != nil {
		return zero, fmt.Errorf("cms: insert content: %w", err)
	}
	for locale, payload := range in.Locales {
		if _, err := tx.Exec(ctx, `INSERT INTO content_versions (content_id,version,locale,payload,status)
			VALUES ($1,1,$2,$3::jsonb,$4)`, id, locale, string(payload), ContentDraft); err != nil {
			return zero, fmt.Errorf("cms: insert version: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return zero, err
	}
	return s.GetContent(ctx, in.TenantID, id)
}

func nullableString(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func contentTypeValid(t ContentType) bool {
	switch t {
	case TypeBanner, TypeAnnouncement, TypePopup, TypePlacement, TypeLanding, TypeLegal:
		return true
	}
	return false
}

// SubmitForReview moves DRAFT → PENDING_REVIEW (CMS-003).
func (s *Store) SubmitForReview(ctx context.Context, tenantID, id string) (Content, error) {
	return s.transition(ctx, tenantID, id, ContentDraft, ContentPendingReview)
}

func (s *Store) transition(ctx context.Context, tenantID, id string, from, to ContentStatus) (Content, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE content_items SET status=$1 WHERE id=$2 AND tenant_id=$3 AND status=$4`, to, id, tenantID, from)
	if err != nil {
		return Content{}, err
	}
	if tag.RowsAffected() == 0 {
		return Content{}, &Violation{Code: "CMS_STATE_INVALID", HTTPStatus: 409, Detail: "invalid state transition"}
	}
	return s.GetContent(ctx, tenantID, id)
}

// Publish enforces the review gate (CMS-003), locale completeness (CMS-005)
// and versioning (CMS-006): publishing creates a new version snapshot.
func (s *Store) Publish(ctx context.Context, tenantID, id, actor string) (Content, error) {
	c, err := s.GetContent(ctx, tenantID, id)
	if err != nil {
		return c, err
	}
	if c.Status != ContentPendingReview && c.Status != ContentScheduled {
		return c, &Violation{Code: "CMS_STATE_INVALID", HTTPStatus: 409, Detail: "content must be pending review or scheduled"}
	}
	if s.review == nil {
		return c, &Violation{Code: "CMS_REVIEW_UNAVAILABLE", HTTPStatus: 503, Detail: "review checker not configured"}
	}
	approved, err := s.review.Approved(ctx, tenantID, "cms.content", id)
	if err != nil {
		return c, err
	}
	if !approved {
		return c, &Violation{Code: "CMS_NOT_APPROVED", HTTPStatus: 409, Detail: "content not approved"}
	}
	// locale completeness: every versioned locale must be present and non-empty.
	var empty int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM content_versions WHERE content_id=$1 AND (payload IS NULL OR payload='{}'::jsonb)`, id).Scan(&empty); err != nil {
		return c, err
	}
	if empty > 0 {
		return c, &Violation{Code: "CMS_LOCALE_INCOMPLETE", HTTPStatus: 422, Detail: "some locales are missing"}
	}
	// version bump: new version row per locale, rollback also creates a version.
	newVersion := c.CurrentVersion + 1
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return c, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `SELECT locale, payload FROM content_versions WHERE content_id=$1 AND version=$2`, id, c.CurrentVersion)
	if err != nil {
		return c, err
	}
	type lp struct {
		locale  string
		payload string
	}
	var pairs []lp
	for rows.Next() {
		var p lp
		if err := rows.Scan(&p.locale, &p.payload); err != nil {
			rows.Close()
			return c, err
		}
		pairs = append(pairs, p)
	}
	rows.Close()
	for _, p := range pairs {
		if _, err := tx.Exec(ctx, `INSERT INTO content_versions (content_id,version,locale,payload,status)
			VALUES ($1,$2,$3,$4::jsonb,$5)`, id, newVersion, p.locale, p.payload, ContentPublished); err != nil {
			return c, err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE content_items SET status=$1, current_version=$2, approved_at=now() WHERE id=$3`,
		ContentPublished, newVersion, id); err != nil {
		return c, err
	}
	if err := tx.Commit(ctx); err != nil {
		return c, err
	}
	_ = actor
	return s.GetContent(ctx, tenantID, id)
}

// Rollback reverts to a prior version by creating a NEW version (v1→v2→v3),
// never mutating history (CMS-006).
func (s *Store) Rollback(ctx context.Context, tenantID, id, actor string, toVersion int) (Content, error) {
	c, err := s.GetContent(ctx, tenantID, id)
	if err != nil {
		return c, err
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM content_versions WHERE content_id=$1 AND version=$2)`, id, toVersion).Scan(&exists); err != nil {
		return c, err
	}
	if !exists {
		return c, &Violation{Code: "CMS_VERSION_NOT_FOUND", HTTPStatus: 404, Detail: "target version not found"}
	}
	newVersion := c.CurrentVersion + 1
	rows, err := s.pool.Query(ctx, `SELECT locale, payload FROM content_versions WHERE content_id=$1 AND version=$2`, id, toVersion)
	if err != nil {
		return c, err
	}
	type lp struct{ locale, payload string }
	var pairs []lp
	for rows.Next() {
		var p lp
		if err := rows.Scan(&p.locale, &p.payload); err != nil {
			rows.Close()
			return c, err
		}
		pairs = append(pairs, p)
	}
	rows.Close()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return c, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, p := range pairs {
		if _, err := tx.Exec(ctx, `INSERT INTO content_versions (content_id,version,locale,payload,status) VALUES ($1,$2,$3,$4::jsonb,$5)
			ON CONFLICT (content_id,version,locale) DO NOTHING`, id, newVersion, p.locale, p.payload, ContentPublished); err != nil {
			return c, err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE content_items SET current_version=$1, status=$2 WHERE id=$3`, newVersion, ContentPublished, id); err != nil {
		return c, err
	}
	if err := tx.Commit(ctx); err != nil {
		return c, err
	}
	_ = actor
	return s.GetContent(ctx, tenantID, id)
}

// Offline moves PUBLISHED → OFFLINE (CMS-003).
func (s *Store) Offline(ctx context.Context, tenantID, id string) (Content, error) {
	return s.transition(ctx, tenantID, id, ContentPublished, ContentOffline)
}

// GetContent returns one tenant-scoped content item.
func (s *Store) GetContent(ctx context.Context, tenantID, id string) (Content, error) {
	var c Content
	var audience, schedule []byte
	err := s.pool.QueryRow(ctx, `SELECT id,tenant_id,type,COALESCE(slot,''),status,priority,weight,
		audience::text,schedule::text,current_version,created_by,approved_at,created_at
		FROM content_items WHERE id=$1 AND tenant_id=$2`, id, tenantID).
		Scan(&c.ID, &c.TenantID, &c.Type, &c.Slot, &c.Status, &c.Priority, &c.Weight,
			&audience, &schedule, &c.CurrentVersion, &c.CreatedBy, &c.ApprovedAt, &c.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, &Violation{Code: "CMS_NOT_FOUND", HTTPStatus: 404}
	}
	if err != nil {
		return c, err
	}
	c.Audience, c.Schedule = json.RawMessage(audience), json.RawMessage(schedule)
	return c, nil
}

// Versions returns all versions of a content item, newest first.
func (s *Store) Versions(ctx context.Context, tenantID, id string) ([]ContentVersion, error) {
	rows, err := s.pool.Query(ctx, `SELECT v.content_id,v.version,v.locale,v.payload::text,v.status,v.created_at
		FROM content_versions v JOIN content_items c ON c.id=v.content_id
		WHERE v.content_id=$1 AND c.tenant_id=$2 ORDER BY v.version DESC, v.locale`, id, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ContentVersion
	for rows.Next() {
		var v ContentVersion
		var raw string
		if err := rows.Scan(&v.ContentID, &v.Version, &v.Locale, &raw, &v.Status, &v.CreatedAt); err != nil {
			return nil, err
		}
		v.Payload = json.RawMessage(raw)
		out = append(out, v)
	}
	if out == nil {
		out = []ContentVersion{}
	}
	return out, rows.Err()
}
