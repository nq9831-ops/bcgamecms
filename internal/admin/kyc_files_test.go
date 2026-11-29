package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"bcgame/internal/auth"
)

type fakeKYCDocumentOpener struct {
	data      []byte
	mime      string
	err       error
	tenantID  string
	userID    string
	fileID    string
	callCount int
}

func (f *fakeKYCDocumentOpener) OpenKYCDocument(_ context.Context, tenantID, userID, fileID string) (io.ReadCloser, string, error) {
	f.callCount++
	f.tenantID = tenantID
	f.userID = userID
	f.fileID = fileID
	if f.err != nil {
		return nil, "", f.err
	}
	return io.NopCloser(bytes.NewReader(f.data)), f.mime, nil
}

func seedKYCFiles(t *testing.T, env testEnv, size int) {
	t.Helper()
	execInSchema(t, authTestSchema, fmt.Sprintf(`
		INSERT INTO kyc_records
			(id, tenant_id, user_id, level, doc_type, doc_no_enc, doc_no_hash, name_enc,
			 front_file_id, cross_tenant_hit, status)
		VALUES
			('kyc-file-1', 't1', 'u1', 1, 'ID_CARD', '\x01', '\x01', '\x11', 'file-1', false, 1),
			('kyc-file-2', 't2', 'u3', 1, 'ID_CARD', '\x02', '\x02', '\x12', 'file-2', true, 1);
		INSERT INTO kyc_files
			(id, tenant_id, user_id, kind, path, mime, bytes, sha256, status)
		VALUES
			('file-1', 't1', 'u1', 'front', '/sensitive/kyc/path/file-1', 'image/png', %d, 'digest-1', 1),
			('file-2', 't2', 'u3', 'front', '/sensitive/kyc/path/file-2', 'image/jpeg', 3, 'digest-2', 1);`, size))
}

func kycFileHandler(env testEnv, opener *fakeKYCDocumentOpener) http.Handler {
	return env.store.NewHandler(adminTestToken, adminTestActor, env.store.RegisterKYCFilesRoutes(opener))
}

func TestKYCFileDownloadSetsHeadersAndAuditsEvent(t *testing.T) {
	env := setupAdmin(t)
	payload := []byte("kyc-image-bytes")
	seedKYCFiles(t, env, len(payload))
	opener := &fakeKYCDocumentOpener{data: payload, mime: "image/png"}
	handler := kycFileHandler(env, opener)

	rec := serveRequest(t, handler, "/v1/admin/kyc/kyc-file-1/files/front?tenant_id=t1", "Bearer "+adminTestToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("download = %d %q, want 200", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "image/png" {
		t.Fatalf("Content-Type = %q, want image/png", got)
	}
	if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(len(payload)) {
		t.Fatalf("Content-Length = %q, want %d", got, len(payload))
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if !bytes.Equal(rec.Body.Bytes(), payload) {
		t.Fatalf("body = %q, want %q", rec.Body.Bytes(), payload)
	}
	if opener.callCount != 1 || opener.tenantID != "t1" || opener.userID != "u1" || opener.fileID != "file-1" {
		t.Fatalf("OpenKYCDocument args = calls %d tenant %q user %q file %q", opener.callCount, opener.tenantID, opener.userID, opener.fileID)
	}

	var params []byte
	if err := env.pool.QueryRow(context.Background(), `
		SELECT params_summary FROM adm_admin_report.admin_audit_logs
		WHERE path = '/v1/admin/kyc/kyc-file-1/files/front'`).Scan(&params); err != nil {
		t.Fatalf("read audit: %v", err)
	}
	var summary struct {
		Event    string   `json:"event"`
		Resource string   `json:"resource_id"`
		Kind     string   `json:"kind"`
		Bytes    int64    `json:"bytes"`
		Tenant   []string `json:"tenant_id"`
	}
	if err := json.Unmarshal(params, &summary); err != nil {
		t.Fatalf("decode audit: %v", err)
	}
	if summary.Event != "kyc_file_download" || summary.Resource != "file-1" || summary.Kind != "front" || summary.Bytes != int64(len(payload)) {
		t.Fatalf("audit event = %+v", summary)
	}
	if strings.Contains(string(params), "/sensitive/kyc/path") {
		t.Fatalf("audit leaked raw path: %s", params)
	}
}

func TestKYCFileDownloadRejectsCrossTenantAndInvalidKind(t *testing.T) {
	env := setupAdmin(t)
	seedKYCFiles(t, env, 3)
	opener := &fakeKYCDocumentOpener{data: []byte("abc"), mime: "image/jpeg"}
	handler := kycFileHandler(env, opener)

	for _, tc := range []struct {
		name   string
		target string
		status int
	}{
		{name: "cross tenant", target: "/v1/admin/kyc/kyc-file-2/files/front?tenant_id=t1", status: http.StatusNotFound},
		{name: "missing record", target: "/v1/admin/kyc/missing/files/front?tenant_id=t1", status: http.StatusNotFound},
		{name: "invalid kind", target: "/v1/admin/kyc/kyc-file-1/files/passport?tenant_id=t1", status: http.StatusBadRequest},
		{name: "missing tenant", target: "/v1/admin/kyc/kyc-file-1/files/front", status: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveRequest(t, handler, tc.target, "Bearer "+adminTestToken)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.status, rec.Body.String())
			}
		})
	}
	if opener.callCount != 0 {
		t.Fatalf("opener called %d times for rejected requests", opener.callCount)
	}
}

func TestKYCFileDownloadMapsMissingDocumentTo404(t *testing.T) {
	env := setupAdmin(t)
	seedKYCFiles(t, env, 3)
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "auth sentinel", err: auth.ErrKYCDocumentNotFound},
		{name: "wrapped filesystem not found", err: fmt.Errorf("open kyc document: %w", fs.ErrNotExist)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opener := &fakeKYCDocumentOpener{err: tc.err}
			handler := kycFileHandler(env, opener)

			rec := serveRequest(t, handler, "/v1/admin/kyc/kyc-file-1/files/front?tenant_id=t1", "Bearer "+adminTestToken)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404; body=%s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestKYCFileDownloadAllowsFileLargerThanAuditDefault(t *testing.T) {
	env := setupAdmin(t)
	payload := bytes.Repeat([]byte("x"), (4<<20)+1)
	seedKYCFiles(t, env, len(payload))
	opener := &fakeKYCDocumentOpener{data: payload, mime: "image/png"}
	handler := kycFileHandler(env, opener)

	rec := serveRequest(t, handler, "/v1/admin/kyc/kyc-file-1/files/front?tenant_id=t1", "Bearer "+adminTestToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() != len(payload) {
		t.Fatalf("body length = %d, want %d", rec.Body.Len(), len(payload))
	}
}

func TestKYCFileDownloadReturnsInternalErrorForOpenerFailure(t *testing.T) {
	env := setupAdmin(t)
	seedKYCFiles(t, env, 3)
	opener := &fakeKYCDocumentOpener{err: errors.New("storage unavailable")}
	handler := kycFileHandler(env, opener)

	rec := serveRequest(t, handler, "/v1/admin/kyc/kyc-file-1/files/front?tenant_id=t1", "Bearer "+adminTestToken)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body=%s", rec.Code, rec.Body.String())
	}
}
