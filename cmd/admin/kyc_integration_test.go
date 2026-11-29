package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"bcgame/internal/auth"
	"bcgame/internal/auth/kyctest"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	kycDepositSchema  = "adm_kyc_deposit"
	kycWithdrawSchema = "adm_kyc_withdraw"
	kycGameSchema     = "adm_kyc_game"
	kycAuthSchema     = "adm_kyc_auth"
	kycReportSchema   = "adm_kyc_report"
	kycSupportSchema  = "adm_kyc_support"
)

func TestAdminCommandKYCIntegration(t *testing.T) {
	clearAdminEnv(t)
	t.Setenv("KYC_FILES_DIR", t.TempDir())
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, defaultDatabaseURL)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("ping postgres: %v", err)
	}
	for _, schema := range []string{kycAuthSchema, kycReportSchema} {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q;`, schema, schema)); err != nil {
			t.Fatalf("reset schema %s: %v", schema, err)
		}
	}
	t.Cleanup(func() {
		for _, schema := range []string{kycAuthSchema, kycReportSchema} {
			if _, err := pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE;`, schema)); err != nil {
				t.Errorf("drop schema %s: %v", schema, err)
			}
		}
	})
	for _, migration := range []struct{ schema, path string }{
		{kycAuthSchema, "../../db/auth/migrations/001_init.sql"},
		{kycAuthSchema, "../../db/auth/migrations/002_kyc.sql"},
		{kycAuthSchema, "../../db/auth/migrations/003_security.sql"},
		{kycAuthSchema, "../../db/auth/migrations/004_kyc_files.sql"},
		{kycAuthSchema, "../../db/auth/migrations/005_kyc_liveness.sql"},
		{kycAuthSchema, "../../db/auth/migrations/006_kyc_index_hmac.sql"},
		{kycReportSchema, "../../db/report/migrations/001_admin_audit_logs.sql"},
	} {
		applyCommandMigration(t, migration.schema, migration.path)
	}
	execCommandSQL(t, kycAuthSchema, `
		INSERT INTO users (id, tenant_id, username, status, currency)
		VALUES ('u1', 't1', 'alice', 1, 'CNY'), ('u2', 't1', 'bobby', 1, 'CNY');
		INSERT INTO kyc_records
			(id, tenant_id, user_id, level, doc_type, doc_no_enc, doc_no_hash, name_enc,
			 cross_tenant_hit, status, created_at, doc_no_hash_version)
		VALUES
			('cmd-kyc-1', 't1', 'u1', 1, 'ID_CARD', '\x01', '\x01', '\x11', false, 1, '2026-01-01T00:00:01Z', 2),
			('cmd-kyc-2', 't1', 'u2', 2, 'PASSPORT', '\x02', '\x02', '\x12', true, 1, '2026-01-01T00:00:03Z', 2);`)
	files, err := auth.NewLocalKYCFileStore(os.Getenv("KYC_FILES_DIR"))
	if err != nil {
		t.Fatal(err)
	}
	authStore, err := auth.NewStoreWithSchema(pool, kycAuthSchema)
	if err != nil {
		t.Fatal(err)
	}
	authStore = authStore.WithFileStore(files)
	payload := kyctest.PNG(t)
	fileID, err := authStore.SaveKYCDocument(ctx, "t1", "u1", "front", bytes.NewReader(payload), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	execCommandSQL(t, kycAuthSchema, `UPDATE kyc_records SET front_file_id='`+fileID+`' WHERE id='cmd-kyc-1'`)

	cfg := serviceConfig{
		Version: 1, ListenAddress: "127.0.0.1:18080", AdminToken: adminToken, AdminActor: "ops-kyc",
		DatabaseURL: defaultDatabaseURL,
		Schemas: schemaConfig{
			Deposit: kycDepositSchema, Withdraw: kycWithdrawSchema, Game: kycGameSchema,
			Auth: kycAuthSchema, Report: kycReportSchema, Risk: "adm_kyc_risk", Support: kycSupportSchema,
		},
	}
	handler, err := newHandler(cfg, pool)
	if err != nil {
		t.Fatalf("newHandler: %v", err)
	}
	token := "Bearer " + adminToken
	unauthorized := serveCommandRequest(t, handler, requestCase{method: http.MethodGet, target: "/v1/admin/kyc?tenant_id=t1"})
	if unauthorized.Code != http.StatusUnauthorized || !strings.Contains(unauthorized.Body.String(), `"error"`) {
		t.Fatalf("unauthorized = %d %q", unauthorized.Code, unauthorized.Body.String())
	}
	listed := serveCommandRequest(t, handler, requestCase{method: http.MethodGet, target: "/v1/admin/kyc?tenant_id=t1&status=1", authorization: token})
	if listed.Code != http.StatusOK {
		t.Fatalf("list = %d %q", listed.Code, listed.Body.String())
	}
	var page struct {
		Items []struct {
			ID             string `json:"id"`
			CrossTenantHit bool   `json:"cross_tenant_hit"`
		} `json:"items"`
	}
	decodeCommandJSON(t, listed, &page)
	if len(page.Items) != 2 || page.Items[0].ID != "cmd-kyc-2" || !page.Items[0].CrossTenantHit {
		t.Fatalf("list page = %+v", page)
	}
	document := serveCommandRequest(t, handler, requestCase{method: http.MethodGet, target: "/v1/admin/kyc/cmd-kyc-1/files/front?tenant_id=t1", authorization: token})
	if document.Code != http.StatusOK || !bytes.Equal(document.Body.Bytes(), payload) || document.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("document = %d %q %q", document.Code, document.Body.String(), document.Header().Get("Content-Type"))
	}

	approved := serveCommandRequest(t, handler, requestCase{method: http.MethodPost, target: "/v1/admin/kyc/cmd-kyc-2/approve", authorization: token})
	if approved.Code != http.StatusOK {
		t.Fatalf("approve = %d %q", approved.Code, approved.Body.String())
	}
	var review struct {
		Status         int16 `json:"status"`
		CrossTenantHit bool  `json:"cross_tenant_hit"`
	}
	decodeCommandJSON(t, approved, &review)
	if review.Status != 2 || !review.CrossTenantHit {
		t.Fatalf("approve response = %+v", review)
	}
	conflict := serveCommandRequest(t, handler, requestCase{method: http.MethodPost, target: "/v1/admin/kyc/cmd-kyc-2/approve", authorization: token})
	if conflict.Code != http.StatusConflict || !strings.Contains(conflict.Body.String(), `"error"`) {
		t.Fatalf("second approve = %d %q", conflict.Code, conflict.Body.String())
	}
	missingCode := serveCommandRequest(t, handler, requestCase{method: http.MethodPost, target: "/v1/admin/kyc/cmd-kyc-1/reject", body: `{"note":"missing"}`, authorization: token})
	if missingCode.Code != http.StatusBadRequest || !strings.Contains(missingCode.Body.String(), `"error"`) {
		t.Fatalf("missing code = %d %q", missingCode.Code, missingCode.Body.String())
	}
	rejected := serveCommandRequest(t, handler, requestCase{method: http.MethodPost, target: "/v1/admin/kyc/cmd-kyc-1/reject", body: `{"code":"DOC_MISMATCH","note":"manual"}`, authorization: token})
	if rejected.Code != http.StatusOK {
		t.Fatalf("reject = %d %q", rejected.Code, rejected.Body.String())
	}
	var status int16
	var reviewer, rejectCode string
	var reviewedAt *time.Time
	if err := pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT status, reviewer_id, reject_code, reviewed_at FROM %q.kyc_records WHERE id = 'cmd-kyc-1'`, kycAuthSchema)).
		Scan(&status, &reviewer, &rejectCode, &reviewedAt); err != nil {
		t.Fatalf("query reviewed record: %v", err)
	}
	if status != 3 || reviewer != "ops-kyc" || rejectCode != "DOC_MISMATCH" || reviewedAt == nil {
		t.Fatalf("reviewed record = %d %q %q %v", status, reviewer, rejectCode, reviewedAt)
	}
	var auditCount int
	if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %q.admin_audit_logs`, kycReportSchema)).Scan(&auditCount); err != nil {
		t.Fatalf("count audit: %v", err)
	}
	if auditCount != 7 {
		t.Fatalf("audit count = %d, want 7", auditCount)
	}
}
