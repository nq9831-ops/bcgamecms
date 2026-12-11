package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"testing"
	"time"

	"bcgame/internal/filestore"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type gcTestFiles struct {
	data    map[string][]byte
	deleted []string
}

func newGCTestFiles() *gcTestFiles { return &gcTestFiles{data: map[string][]byte{}} }

func (f *gcTestFiles) Save(_ context.Context, tenantID, namespace, _ string, data []byte, _ string) (string, error) {
	key := tenantID + "/" + namespace + "/" + fmt.Sprintf("%x", sha256.Sum256(data))
	f.data[key] = append([]byte(nil), data...)
	return key, nil
}

func (f *gcTestFiles) Open(_ context.Context, key string) (io.ReadCloser, error) {
	data, ok := f.data[key]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (f *gcTestFiles) Delete(_ context.Context, key string) error {
	if _, ok := f.data[key]; !ok {
		return fmt.Errorf("object %s not found", key)
	}
	delete(f.data, key)
	f.deleted = append(f.deleted, key)
	return nil
}

func (f *gcTestFiles) Stat(_ context.Context, key string) (int64, error) {
	data, ok := f.data[key]
	if !ok {
		return 0, os.ErrNotExist
	}
	return int64(len(data)), nil
}

func (f *gcTestFiles) List(context.Context) ([]filestore.FileInfo, error) { return nil, nil }

func gcTestDB(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	schema := newPhase3Schema(t, "../../db/cms/migrations/001_init.sql")
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		base = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
	}
	cfg, err := pgxpool.ParseConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool, schema
}

func gcInsertAsset(t *testing.T, pool *pgxpool.Pool, schema, id, tenant, key string, status int16) {
	t.Helper()
	table := pgx.Identifier{schema, "media_assets"}.Sanitize()
	_, err := pool.Exec(context.Background(), `INSERT INTO `+table+`
		(id,tenant_id,kind,mime,size_bytes,checksum,storage_key,status,created_at)
		VALUES ($1,$2,'image','image/png',1,'sum',$3,$4,now()-interval '2 hours')`, id, tenant, key, status)
	if err != nil {
		t.Fatal(err)
	}
}

func gcAssetExists(t *testing.T, pool *pgxpool.Pool, schema, id string) bool {
	t.Helper()
	table := pgx.Identifier{schema, "media_assets"}.Sanitize()
	var exists bool
	if err := pool.QueryRow(context.Background(), `SELECT EXISTS(SELECT 1 FROM `+table+` WHERE id=$1)`, id).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}

func gcNewCollector(t *testing.T, pool *pgxpool.Pool, schema string, files filestore.Store, tenants ...string) *filestoreGC {
	t.Helper()
	gc, err := newFilestoreGC(pool, files, filestoreGCConfig{
		Schema: schema, Tenants: tenants, OlderThan: time.Minute, Logger: discardLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return gc
}

// Default-off behaviour must be zero-change: no pool, no filestore and no job.
func TestFilestoreGCDisabledByDefault(t *testing.T) {
	for _, value := range []string{"", "false", "not-a-bool"} {
		t.Run(fmt.Sprintf("value=%q", value), func(t *testing.T) {
			t.Setenv(filestoreGCEnabledEnv, value)
			jobs := newPhase5GCJobs(context.Background(), func(...string) (*pgxpool.Pool, error) {
				t.Fatal("newPool must not be called when filestore GC is disabled")
				return nil, nil
			}, Config{Tenants: []string{"t1"}}, discardLogger())
			if len(jobs) != 0 {
				t.Fatalf("jobs=%d, want 0", len(jobs))
			}
		})
	}
}

func TestFilestoreGCJobRegisteredWhenOptedIn(t *testing.T) {
	schema := newPhase3Schema(t, "../../db/cms/migrations/001_init.sql")
	t.Setenv(filestoreGCEnabledEnv, "true")
	t.Setenv(filestoreGCSchemaEnv, schema)
	t.Setenv("CMS_FILESTORE_URL", "")
	t.Setenv("CMS_FILES_DIR", t.TempDir())

	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		base = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
	}
	var pools []*pgxpool.Pool
	t.Cleanup(func() {
		for _, pool := range pools {
			pool.Close()
		}
	})
	jobs := newPhase5GCJobs(context.Background(), func(...string) (*pgxpool.Pool, error) {
		pool, err := pgxpool.New(context.Background(), base)
		if err == nil {
			pools = append(pools, pool)
		}
		return pool, err
	}, Config{Tenants: []string{"t1"}}, discardLogger())
	if len(jobs) != 1 || jobs[0].Name() != "filestoreGC" {
		t.Fatalf("jobs=%v, want one filestoreGC job", jobs)
	}
}

// Content payload references block deletion even when the asset is old trash.
func TestFilestoreGCReferenceCheckBlocksDeletion(t *testing.T) {
	pool, schema := gcTestDB(t)
	files := newGCTestFiles()
	key, err := files.Save(context.Background(), "t1", "cms-media", "image", []byte("referenced"), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	gcInsertAsset(t, pool, schema, "media-ref", "t1", key, 4)
	content := pgx.Identifier{schema, "content_items"}.Sanitize()
	versions := pgx.Identifier{schema, "content_versions"}.Sanitize()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO `+content+` (id,tenant_id,type,status,schedule,created_by)
		VALUES ('content-1','t1','banner',4,'{}','tester')`); err != nil {
		t.Fatal(err)
	}
	payload := fmt.Sprintf(`{"blocks":[{"type":"image","src":%q}]}`, key)
	if _, err := pool.Exec(ctx, `INSERT INTO `+versions+` (content_id,version,locale,payload,status)
		VALUES ('content-1',1,'en-US',$1::jsonb,4)`, payload); err != nil {
		t.Fatal(err)
	}

	if err := gcNewCollector(t, pool, schema, files, "t1").Run(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := files.data[key]; !ok {
		t.Fatal("referenced object was physically deleted")
	}
	if !gcAssetExists(t, pool, schema, "media-ref") {
		t.Fatal("referenced media row was removed")
	}
}

// With no content or media references, both object and metadata are removed.
func TestFilestoreGCDeletesUnreferencedTrash(t *testing.T) {
	pool, schema := gcTestDB(t)
	files := newGCTestFiles()
	key, err := files.Save(context.Background(), "t1", "cms-media", "image", []byte("orphan"), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	gcInsertAsset(t, pool, schema, "media-free", "t1", key, 4)
	// Rejected media (status=3) is a reclaimable candidate but not trash.
	otherKey, err := files.Save(context.Background(), "t1", "cms-media", "image", []byte("rejected"), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	gcInsertAsset(t, pool, schema, "media-rejected", "t1", otherKey, 3)

	if err := gcNewCollector(t, pool, schema, files, "t1").Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := files.data[key]; ok {
		t.Fatal("unreferenced object was not deleted")
	}
	if len(files.deleted) != 1 || files.deleted[0] != key {
		t.Fatalf("deleted=%v, want [%s]", files.deleted, key)
	}
	if gcAssetExists(t, pool, schema, "media-free") {
		t.Fatal("reclaimed media row still exists")
	}
	if !gcAssetExists(t, pool, schema, "media-rejected") {
		t.Fatal("rejected media must not be physically reclaimed")
	}
}

// A second media row pointing at the same content-addressed key blocks GC.
func TestFilestoreGCSkipsSharedStorageKey(t *testing.T) {
	pool, schema := gcTestDB(t)
	files := newGCTestFiles()
	key, err := files.Save(context.Background(), "t1", "cms-media", "image", []byte("shared"), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	gcInsertAsset(t, pool, schema, "media-shared-1", "t1", key, 4)
	gcInsertAsset(t, pool, schema, "media-shared-2", "t1", key, 4)

	if err := gcNewCollector(t, pool, schema, files, "t1").Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := files.data[key]; !ok {
		t.Fatal("shared object was physically deleted")
	}
	for _, id := range []string{"media-shared-1", "media-shared-2"} {
		if !gcAssetExists(t, pool, schema, id) {
			t.Fatalf("shared media row %s was removed", id)
		}
	}
}

// An uncertain reference check must skip the candidate, not delete the object.
func TestFilestoreGCReferenceCheckFailureFailsSafe(t *testing.T) {
	pool, schema := gcTestDB(t)
	files := newGCTestFiles()
	key, err := files.Save(context.Background(), "t1", "cms-media", "image", []byte("uncertain"), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	gcInsertAsset(t, pool, schema, "media-uncertain", "t1", key, 4)
	if _, err := pool.Exec(context.Background(), "DROP TABLE "+pgx.Identifier{schema, "content_versions"}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	gc := gcNewCollector(t, pool, schema, files, "t1")

	if err := gc.Run(context.Background()); err == nil {
		t.Fatal("expected reference check error")
	}
	if _, ok := files.data[key]; !ok {
		t.Fatal("object deleted after a failed reference check")
	}
	if !gcAssetExists(t, pool, schema, "media-uncertain") {
		t.Fatal("media row removed after a failed reference check")
	}
	if len(files.deleted) != 0 {
		t.Fatalf("deleted=%v, want none", files.deleted)
	}
}
