package cms

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/oklog/ulid/v2"
)

// CreateLegalDocument inserts a new version (CMS-020~021). Old versions remain
// archived; uniqueness is (tenant, kind, locale, version).
func (s *Store) CreateLegalDocument(ctx context.Context, in LegalDocumentInput) (LegalDocument, error) {
	var doc LegalDocument
	if in.TenantID == "" || in.Version == "" || in.Locale == "" || in.BodyMD == "" {
		return doc, &Violation{Code: "CMS_LEGAL_INVALID", HTTPStatus: 422, Detail: "tenant/version/locale/body required"}
	}
	if !legalKindValid(in.Kind) {
		return doc, &Violation{Code: "CMS_LEGAL_INVALID_KIND", HTTPStatus: 422, Detail: "invalid kind"}
	}
	if in.EffectiveAt.IsZero() {
		in.EffectiveAt = time.Now().UTC()
	}
	id := "legal-" + ulid.Make().String()
	_, err := s.pool.Exec(ctx, `INSERT INTO legal_documents
		(id,tenant_id,kind,locale,version,body_md,effective_at) VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		id, in.TenantID, in.Kind, in.Locale, in.Version, in.BodyMD, in.EffectiveAt)
	if err != nil {
		if isUniqueViolation(err) {
			return doc, &Violation{Code: "CMS_LEGAL_DUPLICATE", HTTPStatus: 409, Detail: "version exists"}
		}
		return doc, fmt.Errorf("cms: create legal: %w", err)
	}
	return s.GetLegalDocument(ctx, in.TenantID, id)
}

func legalKindValid(k LegalKind) bool {
	switch k {
	case LegalTerms, LegalPrivacy, LegalResponsible, LegalLicense:
		return true
	}
	return false
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// CurrentLegal returns the effective legal doc for (kind, locale): the latest
// version whose effective_at <= now. Before a new version takes effect the old
// one is shown (CMS-021).
func (s *Store) CurrentLegal(ctx context.Context, tenantID string, kind LegalKind, locale string) (LegalDocument, error) {
	var doc LegalDocument
	err := s.pool.QueryRow(ctx, `SELECT id,tenant_id,kind,locale,version,body_md,effective_at,archived_at
		FROM legal_documents WHERE tenant_id=$1 AND kind=$2 AND locale=$3 AND effective_at<=now()
		ORDER BY effective_at DESC, version DESC LIMIT 1`, tenantID, kind, locale).
		Scan(&doc.ID, &doc.TenantID, &doc.Kind, &doc.Locale, &doc.Version, &doc.BodyMD, &doc.EffectiveAt, &doc.ArchivedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return doc, &Violation{Code: "CMS_LEGAL_NOT_FOUND", HTTPStatus: 404}
	}
	return doc, err
}

// GetLegalDocument fetches one doc by id.
func (s *Store) GetLegalDocument(ctx context.Context, tenantID, id string) (LegalDocument, error) {
	var doc LegalDocument
	err := s.pool.QueryRow(ctx, `SELECT id,tenant_id,kind,locale,version,body_md,effective_at,archived_at
		FROM legal_documents WHERE id=$1 AND tenant_id=$2`, id, tenantID).
		Scan(&doc.ID, &doc.TenantID, &doc.Kind, &doc.Locale, &doc.Version, &doc.BodyMD, &doc.EffectiveAt, &doc.ArchivedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return doc, &Violation{Code: "CMS_LEGAL_NOT_FOUND", HTTPStatus: 404}
	}
	return doc, err
}

// ArchiveLegal marks an old version archived (CMS-021); only versions that are
// no longer effective should be archived.
func (s *Store) ArchiveLegal(ctx context.Context, tenantID, id string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE legal_documents SET archived_at=now()
		WHERE id=$1 AND tenant_id=$2 AND archived_at IS NULL`, id, tenantID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return &Violation{Code: "CMS_LEGAL_NOT_ARCHIVABLE", HTTPStatus: 409}
	}
	return nil
}

// ListLegalHistory returns all versions of a kind/locale for archival search
// (CMS-025, 10-year retention is an operational policy on this data).
func (s *Store) ListLegalHistory(ctx context.Context, tenantID string, kind LegalKind, locale string) ([]LegalDocument, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,tenant_id,kind,locale,version,body_md,effective_at,archived_at
		FROM legal_documents WHERE tenant_id=$1 AND kind=$2 AND locale=$3 ORDER BY effective_at DESC`, tenantID, kind, locale)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LegalDocument
	for rows.Next() {
		var d LegalDocument
		if err := rows.Scan(&d.ID, &d.TenantID, &d.Kind, &d.Locale, &d.Version, &d.BodyMD, &d.EffectiveAt, &d.ArchivedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	if out == nil {
		out = []LegalDocument{}
	}
	return out, rows.Err()
}
