package admin_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"bcgame/internal/auth"

	"github.com/jackc/pgx/v5/pgxpool"
)

type kycItem struct {
	ID             string    `json:"id"`
	UserID         string    `json:"user_id"`
	DocType        string    `json:"doc_type"`
	Level          int16     `json:"level"`
	Status         int16     `json:"status"`
	CrossTenantHit bool      `json:"cross_tenant_hit"`
	CreatedAt      time.Time `json:"created_at"`
}

type kycReviewResponse struct {
	ID             string `json:"id"`
	Status         int16  `json:"status"`
	CrossTenantHit bool   `json:"cross_tenant_hit"`
}

func setupKYCHandler(t *testing.T, env testEnv) http.Handler {
	t.Helper()
	authStore, err := auth.NewStoreWithSchema(env.pool, authTestSchema)
	if err != nil {
		t.Fatalf("auth.NewStoreWithSchema: %v", err)
	}
	return env.store.NewHandler(adminTestToken, adminTestActor, env.store.RegisterKYCRoutes(authStore))
}

func seedKYCRecords(t *testing.T, env testEnv) {
	t.Helper()
	execInSchema(t, authTestSchema, `
		INSERT INTO kyc_records
			(id, tenant_id, user_id, level, doc_type, doc_no_enc, doc_no_hash, name_enc,
			 cross_tenant_hit, status, created_at, doc_no_hash_version)
		VALUES
			('kyc-1', 't1', 'u1', 1, 'ID_CARD', '\x01', '\x01', '\x11', false, 1, '2026-01-01T00:00:01Z', 2),
			('kyc-2', 't1', 'u2', 2, 'PASSPORT', '\x02', '\x02', '\x12', true, 1, '2026-01-01T00:00:03Z', 2),
			('kyc-3', 't2', 'u3', 1, 'ID_CARD', '\x03', '\x03', '\x13', true, 1, '2026-01-01T00:00:04Z', 2);`)
}

func serveKYCRequest(t *testing.T, handler http.Handler, method, target, body, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", token)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestAuthorizeKYCReviewUsesEffectiveBodyTenant(t *testing.T) {
	for _, tc := range []struct {
		action string
		body   string
	}{
		{action: "approve", body: `{"tenant_id":"t2"}`},
		{action: "reject", body: `{"tenant_id":"t2","code":"DOC_MISMATCH"}`},
	} {
		t.Run(tc.action, func(t *testing.T) {
			env := setupAuthorizeStore(t)
			grantAdminPermission(t, env, "kyc.review", "t2")
			if _, err := env.pool.Exec(context.Background(), `INSERT INTO `+rbacTestSchema+`.admin_user_roles VALUES ('t2', 1, 2)`); err != nil {
				t.Fatal(err)
			}
			rec := serveKYCRequest(t, setupKYCHandler(t, env), http.MethodPost,
				"/v1/admin/kyc/kyc-1/"+tc.action, tc.body, "Bearer "+adminTestToken)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("cross-tenant %s = %d, want 404; body=%s", tc.action, rec.Code, rec.Body.String())
			}
			var status int16
			var reviewerID *string
			if err := env.pool.QueryRow(context.Background(), `SELECT status, reviewer_id FROM `+authTestSchema+`.kyc_records WHERE id='kyc-1'`).Scan(&status, &reviewerID); err != nil {
				t.Fatal(err)
			}
			if status != 1 || reviewerID != nil {
				t.Fatalf("cross-tenant review mutated record: status=%d reviewer=%v", status, reviewerID)
			}
		})
	}
}

func TestKYCRoutesExplicitTenantCannotReviewOtherTenantRecord(t *testing.T) {
	env := setupAdmin(t)
	seedKYCRecords(t, env)
	handler := setupKYCHandler(t, env)
	token := "Bearer " + adminTestToken
	for _, tc := range []struct {
		action string
		body   string
	}{
		{action: "approve"},
		{action: "reject", body: `{"code":"DOC_MISMATCH"}`},
	} {
		rec := serveKYCRequest(t, handler, http.MethodPost, "/v1/admin/kyc/kyc-3/"+tc.action+"?tenant_id=t1", tc.body, token)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("cross-tenant %s = %d, want 404; body=%s", tc.action, rec.Code, rec.Body.String())
		}
	}
	var status int16
	var reviewerID *string
	if err := env.pool.QueryRow(context.Background(), `SELECT status, reviewer_id FROM `+authTestSchema+`.kyc_records WHERE id='kyc-3'`).Scan(&status, &reviewerID); err != nil {
		t.Fatal(err)
	}
	if status != 1 || reviewerID != nil {
		t.Fatalf("cross-tenant review mutated record: status=%d reviewer=%v", status, reviewerID)
	}
}

func TestKYCRoutesRequireBearerAuthentication(t *testing.T) {
	env := setupAdmin(t)
	seedKYCRecords(t, env)
	handler := setupKYCHandler(t, env)
	rec := serveKYCRequest(t, handler, http.MethodGet, "/v1/admin/kyc?tenant_id=t1", "", "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401; body=%s", rec.Code, rec.Body.String())
	}
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil || envelope.Error.Code == "" || envelope.Error.Message == "" {
		t.Fatalf("unauthorized body = %q, want error envelope", rec.Body.String())
	}
}

func TestKYCRoutesListAndPagination(t *testing.T) {
	env := setupAdmin(t)
	seedKYCRecords(t, env)
	handler := setupKYCHandler(t, env)
	token := "Bearer " + adminTestToken
	first := decodePage[kycItem](t, serveRequest(t, handler,
		"/v1/admin/kyc?tenant_id=t1&status=1&limit=1", token))
	if len(first.Items) != 1 || first.Items[0].ID != "kyc-2" || !first.Items[0].CrossTenantHit || first.NextCursor == "" {
		t.Fatalf("first page = %+v", first)
	}
	second := decodePage[kycItem](t, serveRequest(t, handler,
		"/v1/admin/kyc?tenant_id=t1&status=1&limit=1&cursor="+url.QueryEscape(first.NextCursor), token))
	if len(second.Items) != 1 || second.Items[0].ID != "kyc-1" || second.Items[0].CrossTenantHit || second.NextCursor != "" {
		t.Fatalf("second page = %+v", second)
	}
	other := decodePage[kycItem](t, serveRequest(t, handler, "/v1/admin/kyc?tenant_id=t2", token))
	if len(other.Items) != 1 || other.Items[0].ID != "kyc-3" {
		t.Fatalf("other tenant page = %+v", other)
	}
	for _, target := range []string{
		"/v1/admin/kyc",
		"/v1/admin/kyc?tenant_id=t1&limit=0",
		"/v1/admin/kyc?tenant_id=t1&status=9",
		"/v1/admin/kyc?tenant_id=t1&cursor=bad",
	} {
		rec := serveRequest(t, handler, target, token)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"error"`) {
			t.Fatalf("%s = %d %q, want 400 error envelope", target, rec.Code, rec.Body.String())
		}
	}
}

func TestKYCListReturnsServerErrorForDatabaseFailure(t *testing.T) {
	env := setupAdmin(t)
	pool, err := pgxpool.New(context.Background(), adminTestDSN)
	if err != nil {
		t.Fatalf("create pool: %v", err)
	}
	pool.Close()
	authStore, err := auth.NewStoreWithSchema(pool, authTestSchema)
	if err != nil {
		t.Fatalf("NewStoreWithSchema: %v", err)
	}
	mux := http.NewServeMux()
	env.store.RegisterKYCRoutes(authStore)(mux)
	rec := serveKYCRequest(t, mux, http.MethodGet, "/v1/admin/kyc?tenant_id=t1", "", "")
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), `"error"`) {
		t.Fatalf("database failure = %d %q, want 500 error envelope", rec.Code, rec.Body.String())
	}
}

func TestKYCRoutesApproveRecordsReviewerAndCrossTenantHit(t *testing.T) {
	env := setupAdmin(t)
	seedKYCRecords(t, env)
	handler := setupKYCHandler(t, env)
	token := "Bearer " + adminTestToken
	rec := serveKYCRequest(t, handler, http.MethodPost, "/v1/admin/kyc/kyc-2/approve", "", token)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve = %d %q, want 200", rec.Code, rec.Body.String())
	}
	var response kycReviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode approve: %v", err)
	}
	if response.ID != "kyc-2" || response.Status != 2 || !response.CrossTenantHit {
		t.Fatalf("approve response = %+v", response)
	}
	var status int16
	var reviewer string
	var reviewedAt *time.Time
	if err := env.pool.QueryRow(context.Background(), `
		SELECT status, reviewer_id, reviewed_at FROM adm_admin_auth.kyc_records WHERE id = 'kyc-2'`).
		Scan(&status, &reviewer, &reviewedAt); err != nil {
		t.Fatalf("query approved record: %v", err)
	}
	if status != 2 || reviewer != adminTestActor || reviewedAt == nil {
		t.Fatalf("approved record = status %d reviewer %q reviewed_at %v", status, reviewer, reviewedAt)
	}
	var action, logReviewer string
	if err := env.pool.QueryRow(context.Background(), `
		SELECT action, reviewer_id FROM adm_admin_auth.kyc_review_logs WHERE record_id = 'kyc-2'`).
		Scan(&action, &logReviewer); err != nil {
		t.Fatalf("query review log: %v", err)
	}
	if action != "APPROVE" || logReviewer != adminTestActor {
		t.Fatalf("review log = %q by %q", action, logReviewer)
	}
	failed := serveKYCRequest(t, handler, http.MethodPost, "/v1/admin/kyc/kyc-2/approve", "", token)
	if failed.Code != http.StatusConflict || !strings.Contains(failed.Body.String(), `"error"`) {
		t.Fatalf("second approve = %d %q, want 409 error envelope", failed.Code, failed.Body.String())
	}
	var auditActor string
	var auditStatus int
	var auditParams []byte
	if err := env.pool.QueryRow(context.Background(), `
		SELECT actor, status_code, params_summary FROM adm_admin_report.admin_audit_logs
		WHERE path = '/v1/admin/kyc/kyc-2/approve' AND status_code = 200 ORDER BY id DESC LIMIT 1`).
		Scan(&auditActor, &auditStatus, &auditParams); err != nil {
		t.Fatalf("query audit: %v", err)
	}
	if auditActor != adminTestActor || auditStatus != http.StatusOK {
		t.Fatalf("audit = actor %q status %d", auditActor, auditStatus)
	}
	var auditSummary struct {
		CrossTenantHit []string `json:"body.cross_tenant_hit"`
	}
	if err := json.Unmarshal(auditParams, &auditSummary); err != nil || len(auditSummary.CrossTenantHit) != 1 || auditSummary.CrossTenantHit[0] != "true" {
		t.Fatalf("audit params missing cross-tenant hit: %s", auditParams)
	}
	var conflictActor string
	var conflictStatus int
	if err := env.pool.QueryRow(context.Background(), `
		SELECT actor, status_code FROM adm_admin_report.admin_audit_logs
		WHERE path = '/v1/admin/kyc/kyc-2/approve' ORDER BY id DESC LIMIT 1`).
		Scan(&conflictActor, &conflictStatus); err != nil {
		t.Fatalf("query conflict audit: %v", err)
	}
	if conflictActor != adminTestActor || conflictStatus != http.StatusConflict {
		t.Fatalf("conflict audit = actor %q status %d", conflictActor, conflictStatus)
	}
}

func TestKYCRoutesAuditCrossTenantHitSurvivesTruncatedSummary(t *testing.T) {
	env := setupAdmin(t)
	seedKYCRecords(t, env)
	handler := setupKYCHandler(t, env)
	query := url.Values{"tenant_id": make([]string, 12)}
	for i := range query["tenant_id"] {
		query["tenant_id"][i] = "t1"
	}
	rec := serveKYCRequest(t, handler, http.MethodPost,
		"/v1/admin/kyc/kyc-2/approve?"+query.Encode(), "", "Bearer "+adminTestToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve = %d %q, want 200", rec.Code, rec.Body.String())
	}
	var params []byte
	if err := env.pool.QueryRow(context.Background(), `
		SELECT params_summary FROM adm_admin_report.admin_audit_logs
		WHERE path = '/v1/admin/kyc/kyc-2/approve' ORDER BY id DESC LIMIT 1`).Scan(&params); err != nil {
		t.Fatalf("query audit: %v", err)
	}
	var summary map[string]json.RawMessage
	if err := json.Unmarshal(params, &summary); err != nil {
		t.Fatalf("decode audit summary: %v", err)
	}
	var hit []string
	if err := json.Unmarshal(summary["body.cross_tenant_hit"], &hit); err != nil || len(hit) != 1 || hit[0] != "true" {
		t.Fatalf("audit summary lost cross-tenant hit: %s", params)
	}
}

func TestKYCRoutesRejectRequiresCodeAndRecordsReview(t *testing.T) {
	env := setupAdmin(t)
	seedKYCRecords(t, env)
	handler := setupKYCHandler(t, env)
	token := "Bearer " + adminTestToken
	missing := serveKYCRequest(t, handler, http.MethodPost, "/v1/admin/kyc/kyc-1/reject", `{"note":"missing code"}`, token)
	if missing.Code != http.StatusBadRequest || !strings.Contains(missing.Body.String(), `"error"`) {
		t.Fatalf("missing code = %d %q, want 400 error envelope", missing.Code, missing.Body.String())
	}
	rec := serveKYCRequest(t, handler, http.MethodPost, "/v1/admin/kyc/kyc-1/reject", `{"code":"DOC_MISMATCH","note":"manual review"}`, token)
	if rec.Code != http.StatusOK {
		t.Fatalf("reject = %d %q, want 200", rec.Code, rec.Body.String())
	}
	var response kycReviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode reject: %v", err)
	}
	if response.ID != "kyc-1" || response.Status != 3 || response.CrossTenantHit {
		t.Fatalf("reject response = %+v", response)
	}
	var status int16
	var rejectCode, reviewer string
	if err := env.pool.QueryRow(context.Background(), `
		SELECT status, reject_code, reviewer_id FROM adm_admin_auth.kyc_records WHERE id = 'kyc-1'`).
		Scan(&status, &rejectCode, &reviewer); err != nil {
		t.Fatalf("query rejected record: %v", err)
	}
	if status != 3 || rejectCode != "DOC_MISMATCH" || reviewer != adminTestActor {
		t.Fatalf("rejected record = %d %q %q", status, rejectCode, reviewer)
	}
	var action, logCode string
	if err := env.pool.QueryRow(context.Background(), `
		SELECT action, reject_code FROM adm_admin_auth.kyc_review_logs WHERE record_id = 'kyc-1'`).
		Scan(&action, &logCode); err != nil {
		t.Fatalf("query review log: %v", err)
	}
	if action != "REJECT" || logCode != "DOC_MISMATCH" {
		t.Fatalf("review log = %q %q", action, logCode)
	}
	missingRecord := serveKYCRequest(t, handler, http.MethodPost, "/v1/admin/kyc/no-such/approve", "", token)
	if missingRecord.Code != http.StatusNotFound || !strings.Contains(missingRecord.Body.String(), `"error"`) {
		t.Fatalf("missing record = %d %q, want 404 error envelope", missingRecord.Code, missingRecord.Body.String())
	}
}

func TestNewStoreWithSchemaRejectsInvalidIdentifier(t *testing.T) {
	env := setupAdmin(t)
	if _, err := auth.NewStoreWithSchema(env.pool, `bad"; DROP SCHEMA public CASCADE; --`); err == nil {
		t.Fatal("NewStoreWithSchema accepted an invalid schema")
	}
}
