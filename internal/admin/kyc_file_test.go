package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"bcgame/internal/auth"
	"bcgame/internal/auth/kyctest"
)

func seedKYCFileForAdmin(t *testing.T, env testEnv, store *auth.Store, kind string, data []byte) (string, string) {
	t.Helper()
	ctx := context.Background()
	if _, err := env.pool.Exec(ctx, `INSERT INTO `+authTestSchema+`.users (id,tenant_id,username) VALUES ('kyc-user','t1','kyc-user')`); err != nil {
		t.Fatal(err)
	}
	fileID, err := store.SaveKYCDocument(ctx, "t1", "kyc-user", kind, bytes.NewReader(data), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	front, back, selfie := "", "", ""
	switch kind {
	case "front":
		front = fileID
	case "back":
		back = fileID
	case "selfie":
		selfie = fileID
	}
	recordID, err := store.SubmitKYCWithFiles(ctx, "t1", "kyc-user", 1, "id_card", "doc-123", "Alice", front, back, selfie)
	if err != nil {
		t.Fatal(err)
	}
	return recordID, fileID
}

func TestKYCFileRouteStreamsDocumentAndAuditsDownload(t *testing.T) {
	env := setupAdmin(t)
	files, err := auth.NewLocalKYCFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store, err := auth.NewStoreWithSchema(env.pool, authTestSchema)
	if err != nil {
		t.Fatal(err)
	}
	store = store.WithFileStore(files).WithKYCIndexKey(bytes.Repeat([]byte{0x5a}, 32))
	payload := kyctest.PNG(t)
	recordID, fileID := seedKYCFileForAdmin(t, env, store, "front", payload)
	handler := env.store.NewHandler(adminTestToken, adminTestActor, env.store.RegisterKYCRoutes(store), env.store.RegisterKYCFilesRoutes(store))

	req := httptest.NewRequest(http.MethodGet, "/v1/admin/kyc/"+recordID+"/files/front?tenant_id=t1", nil)
	req.Header.Set("Authorization", "Bearer "+adminTestToken)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), payload) {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.Bytes())
	}
	if got := rec.Header().Get("Content-Type"); got != "image/png" {
		t.Fatalf("content-type=%q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("cache-control=%q", got)
	}
	if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(len(payload)) {
		t.Fatalf("content-length=%q", got)
	}

	var params []byte
	if err := env.pool.QueryRow(context.Background(), `SELECT params_summary FROM `+auditTestSchema+`.admin_audit_logs WHERE path=$1 ORDER BY id DESC LIMIT 1`, "/v1/admin/kyc/"+recordID+"/files/front").Scan(&params); err != nil {
		t.Fatal(err)
	}
	var summary map[string]any
	if err := json.Unmarshal(params, &summary); err != nil {
		t.Fatal(err)
	}
	if summary["event"] != "kyc_file_download" || summary["resource_id"] != recordID || summary["kind"] != "front" {
		t.Fatalf("audit params=%s", params)
	}
	if summary["bytes"] != float64(len(payload)) {
		t.Fatalf("audit bytes=%v", summary["bytes"])
	}
	if fileID == "" {
		t.Fatal("missing file id")
	}
}

func TestKYCFileRouteRejectsForeignTenantAndKind(t *testing.T) {
	env := setupAdmin(t)
	files, err := auth.NewLocalKYCFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store, err := auth.NewStoreWithSchema(env.pool, authTestSchema)
	if err != nil {
		t.Fatal(err)
	}
	store = store.WithFileStore(files).WithKYCIndexKey(bytes.Repeat([]byte{0x5a}, 32))
	recordID, _ := seedKYCFileForAdmin(t, env, store, "front", kyctest.PNG(t))
	handler := env.store.NewHandler(adminTestToken, adminTestActor, env.store.RegisterKYCRoutes(store), env.store.RegisterKYCFilesRoutes(store))
	for _, tc := range []struct {
		path string
		want int
	}{
		{"/v1/admin/kyc/" + recordID + "/files/front?tenant_id=t2", http.StatusNotFound},
		{"/v1/admin/kyc/" + recordID + "/files/passport?tenant_id=t1", http.StatusBadRequest},
		{"/v1/admin/kyc/missing/files/front?tenant_id=t1", http.StatusNotFound},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Header.Set("Authorization", "Bearer "+adminTestToken)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("%s status=%d want=%d body=%s", tc.path, rec.Code, tc.want, rec.Body.String())
		}
	}
}

func TestKYCFileRouteAllowsMaximumDocumentSize(t *testing.T) {
	env := setupAdmin(t)
	files, err := auth.NewLocalKYCFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store, err := auth.NewStoreWithSchema(env.pool, authTestSchema)
	if err != nil {
		t.Fatal(err)
	}
	store = store.WithFileStore(files).WithKYCIndexKey(bytes.Repeat([]byte{0x5a}, 32))
	payload := kyctest.Sized(t, "image/png", 5<<20)
	recordID, _ := seedKYCFileForAdmin(t, env, store, "front", payload)
	handler := env.store.NewHandler(adminTestToken, adminTestActor, env.store.RegisterKYCRoutes(store), env.store.RegisterKYCFilesRoutes(store))
	req := httptest.NewRequest(http.MethodGet, "/v1/admin/kyc/"+recordID+"/files/front?tenant_id=t1", nil)
	req.Header.Set("Authorization", "Bearer "+adminTestToken)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.Len() != len(payload) {
		t.Fatalf("status=%d bytes=%d want=%d body=%s", rec.Code, rec.Body.Len(), len(payload), strings.TrimSpace(rec.Body.String()))
	}
}
