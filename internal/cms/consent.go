package cms

import (
	"context"
)

// RecordConsent appends an immutable consent row (CMS-022). legal_consents is
// append-only: this service never issues UPDATE or DELETE. IP/UA are recorded
// for audit and cannot be changed after the fact.
func (s *Store) RecordConsent(ctx context.Context, in ConsentInput) (int64, error) {
	if in.TenantID == "" || in.UserID == "" || in.DocID == "" || in.Version == "" {
		return 0, &Violation{Code: "CMS_CONSENT_INVALID", HTTPStatus: 422, Detail: "tenant/user/doc/version required"}
	}
	// verify doc exists and belongs to tenant (no cross-tenant consent)
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM legal_documents WHERE id=$1 AND tenant_id=$2)`,
		in.DocID, in.TenantID).Scan(&exists); err != nil {
		return 0, err
	}
	if !exists {
		return 0, &Violation{Code: "CMS_CONSENT_DOC_NOT_FOUND", HTTPStatus: 404}
	}
	var id int64
	err := s.pool.QueryRow(ctx, `INSERT INTO legal_consents
		(tenant_id,user_id,doc_id,version,ip,ua) VALUES ($1,$2,$3,$4,
		CASE WHEN $5='' THEN NULL ELSE $5::inet END, $6) RETURNING id`,
		in.TenantID, in.UserID, in.DocID, in.Version, in.IP, in.UA).Scan(&id)
	if err != nil {
		return 0, err
	}
	return id, nil
}

// HasConsent reports whether a user has consented to a specific doc version
// (CMS-022, used by auth.Register at merge time).
func (s *Store) HasConsent(ctx context.Context, tenantID, userID, docID, version string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM legal_consents
		WHERE tenant_id=$1 AND user_id=$2 AND doc_id=$3 AND version=$4)`,
		tenantID, userID, docID, version).Scan(&ok)
	return ok, err
}

// CheckRegistrationConsent is the hook auth.Register calls (CMS-022): when
// required, the caller must supply a valid current terms version doc id and
// have recorded consent. The store exposes primitives; auth wiring is by
// the main controller.
func (s *Store) CheckRegistrationConsent(ctx context.Context, tenantID, locale, docID, version string) error {
	if !s.cfg.ConsentRequired {
		return nil
	}
	if docID == "" || version == "" {
		return &Violation{Code: "CMS_CONSENT_REQUIRED", HTTPStatus: 422, Detail: "legal consent required"}
	}
	var valid bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM legal_documents
		WHERE id=$1 AND tenant_id=$2 AND version=$3 AND kind='terms' AND effective_at<=now())`,
		docID, tenantID, version).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return &Violation{Code: "CMS_CONSENT_INVALID_DOC", HTTPStatus: 422, Detail: "invalid or not-yet-effective terms version"}
	}
	_ = locale
	return nil
}
