package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"bcgame/internal/cms"
	"bcgame/internal/filestore"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Phase-5 filestore GC is an opt-in maintenance window, not a default sweep.
// CMS trash (media_assets.status=4) only marks a candidate; this job is the
// composition layer that checks references, drops the metadata row and then
// physically removes the content-addressed object. Any uncertainty skips the
// candidate so a live CMS asset is never broken by a maintenance pass.
const (
	filestoreGCEnabledEnv   = "FILESTORE_GC_ENABLED"
	filestoreGCSchemaEnv    = "SCHEDULER_SCHEMA_CMS"
	filestoreGCRetentionEnv = "FILESTORE_GC_RETENTION"
	filestoreGCInterval     = 1 * time.Hour
	defaultFilestoreGCKeep  = 30 * 24 * time.Hour
	mediaStatusTrashed      = int16(4)
)

// newPhase5GCJobs registers the GC only when FILESTORE_GC_ENABLED is true and
// the CMS schema is migrated. Missing configuration, an unmigrated schema or
// an unusable filestore disables just this job; it never blocks scheduler boot.
func newPhase5GCJobs(
	ctx context.Context,
	newPool func(...string) (*pgxpool.Pool, error),
	cfg Config,
	logger *slog.Logger,
) []Job {
	if enabled, err := strconv.ParseBool(strings.TrimSpace(os.Getenv(filestoreGCEnabledEnv))); err != nil || !enabled {
		if logger != nil {
			logger.Info("scheduler job disabled", "job", "filestoreGC", "reason", filestoreGCEnabledEnv+" is not true")
		}
		return nil
	}
	schema := strings.TrimSpace(os.Getenv(filestoreGCSchemaEnv))
	if schema == "" {
		schema = strings.TrimSpace(os.Getenv("ADMIN_CMS_SCHEMA"))
	}
	if schema == "" {
		if logger != nil {
			logger.Warn("scheduler job disabled", "job", "filestoreGC", "reason", filestoreGCSchemaEnv+" is not configured")
		}
		return nil
	}
	pool, err := newPool(schema)
	if err != nil {
		if logger != nil {
			logger.Warn("scheduler job disabled", "job", "filestoreGC", "reason", err)
		}
		return nil
	}
	if !schemaReady(ctx, pool, schema, "media_assets", "content_items", "content_versions") {
		if logger != nil {
			logger.Warn("scheduler job disabled", "job", "filestoreGC", "reason", "cms schema not migrated")
		}
		return nil
	}
	files, err := schedulerCMSFileStore()
	if err != nil {
		if logger != nil {
			logger.Warn("scheduler job disabled", "job", "filestoreGC", "reason", err)
		}
		return nil
	}
	olderThan := defaultFilestoreGCKeep
	if raw := strings.TrimSpace(os.Getenv(filestoreGCRetentionEnv)); raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil || parsed <= 0 {
			if logger != nil {
				logger.Warn("filestore GC retention invalid, using default", "value", raw, "default", defaultFilestoreGCKeep.String())
			}
		} else {
			olderThan = parsed
		}
	}
	gc, err := newFilestoreGC(pool, files, filestoreGCConfig{
		Schema: schema, Tenants: cfg.Tenants, OlderThan: olderThan, Logger: logger,
	})
	if err != nil {
		if logger != nil {
			logger.Warn("scheduler job disabled", "job", "filestoreGC", "reason", err)
		}
		return nil
	}
	return []Job{operationalJob{
		name: "filestoreGC", interval: filestoreGCInterval, run: gc.Run,
	}}
}

// schedulerCMSFileStore uses the same backend selection as the admin CMS
// upload path: local files by default, remote HTTP when explicitly configured.
// Both scheduler and admin must point at the same store for GC to be coherent.
func schedulerCMSFileStore() (filestore.Store, error) {
	if baseURL := strings.TrimSpace(os.Getenv("CMS_FILESTORE_URL")); baseURL != "" {
		token := os.Getenv("CMS_FILESTORE_TOKEN")
		if token == "" {
			return nil, fmt.Errorf("CMS_FILESTORE_TOKEN is required with CMS_FILESTORE_URL")
		}
		return filestore.NewHTTP(baseURL, token, 10*time.Second, 10<<20)
	}
	root := strings.TrimSpace(os.Getenv("CMS_FILES_DIR"))
	if root == "" {
		root = "./cms-media"
	}
	return filestore.NewLocal(root, 10<<20)
}

type filestoreGCConfig struct {
	Schema    string
	Tenants   []string
	OlderThan time.Duration
	Logger    *slog.Logger
}

type filestoreGC struct {
	pool      *pgxpool.Pool
	cms       *cms.Store
	files     filestore.Store
	tenants   []string
	olderThan time.Duration
	logger    *slog.Logger
	media     string
	content   string
	versions  string
}

func newFilestoreGC(pool *pgxpool.Pool, files filestore.Store, cfg filestoreGCConfig) (*filestoreGC, error) {
	if pool == nil || files == nil {
		return nil, fmt.Errorf("filestore gc: pool and store are required")
	}
	if cfg.Schema == "" || !schemaIdentifier.MatchString(cfg.Schema) {
		return nil, fmt.Errorf("filestore gc: invalid schema identifier")
	}
	if len(cfg.Tenants) == 0 {
		return nil, fmt.Errorf("filestore gc: no tenants configured")
	}
	if cfg.OlderThan <= 0 {
		cfg.OlderThan = defaultFilestoreGCKeep
	}
	store, err := cms.NewStore(pool, cms.Config{Schema: cfg.Schema})
	if err != nil {
		return nil, fmt.Errorf("filestore gc: cms store: %w", err)
	}
	return &filestoreGC{
		pool: pool, cms: store, files: files,
		tenants: cfg.Tenants, olderThan: cfg.OlderThan, logger: cfg.Logger,
		media:    pgx.Identifier{cfg.Schema, "media_assets"}.Sanitize(),
		content:  pgx.Identifier{cfg.Schema, "content_items"}.Sanitize(),
		versions: pgx.Identifier{cfg.Schema, "content_versions"}.Sanitize(),
	}, nil
}

// Run visits trash candidates per tenant. Per-candidate failures are collected
// and skipped so one bad row cannot stop the remaining tenants; callers (the
// scheduler runner) log the joined error and continue with the next tick.
func (g *filestoreGC) Run(ctx context.Context) error {
	var errs []error
	for _, tenant := range g.tenants {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		assets, err := g.cms.ListReclaimable(ctx, tenant, g.olderThan)
		if err != nil {
			errs = append(errs, fmt.Errorf("filestore gc: list tenant %s: %w", tenant, err))
			continue
		}
		for _, asset := range assets {
			// ListReclaimable includes rejected media (status=3); physical
			// deletion is only for the CMS trash (status=4).
			if asset.Status != mediaStatusTrashed {
				continue
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := g.reclaim(ctx, asset); err != nil {
				errs = append(errs, fmt.Errorf("filestore gc: media %s: %w", asset.ID, err))
			}
		}
	}
	return errors.Join(errs...)
}

func (g *filestoreGC) reclaim(ctx context.Context, asset cms.MediaAsset) error {
	if !filestore.ValidateKey(asset.StorageKey) {
		return fmt.Errorf("invalid storage key %q", asset.StorageKey)
	}
	tx, err := g.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var status int16
	var key string
	err = tx.QueryRow(ctx, `SELECT status, storage_key FROM `+g.media+` WHERE id=$1 AND tenant_id=$2 FOR UPDATE`,
		asset.ID, asset.TenantID).Scan(&status, &key)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // restored or already reclaimed by another pass
	}
	if err != nil {
		return err
	}
	if status != mediaStatusTrashed || key != asset.StorageKey {
		return nil // state changed after the candidate list was read
	}
	referenced, err := g.referenced(ctx, tx, asset)
	if err != nil {
		return err // uncertain reference state: skip, never delete
	}
	if referenced {
		if g.logger != nil {
			g.logger.Info("filestore gc skipped", "tenant", asset.TenantID, "media_id", asset.ID,
				"storage_key", key, "reason", "referenced")
		}
		return nil
	}
	tag, err := tx.Exec(ctx, `DELETE FROM `+g.media+`
		WHERE id=$1 AND tenant_id=$2 AND status=4 AND storage_key=$3`, asset.ID, asset.TenantID, key)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return nil
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	// Metadata is removed first: a filestore outage can at worst leave an
	// unreferenced object behind, never a live CMS row with a missing file.
	if err := g.files.Delete(ctx, key); err != nil {
		return fmt.Errorf("delete object %s: %w", key, err)
	}
	if g.logger != nil {
		g.logger.Info("filestore gc reclaimed", "tenant", asset.TenantID, "media_id", asset.ID, "storage_key", key)
	}
	return nil
}

// referenced is fail-safe: any other media row with the same content-addressed
// key, or any CMS content item/version whose JSON mentions the key or the media
// id, blocks physical deletion. strpos (not LIKE) keeps keys with SQL wildcard
// characters literal, and scanning all versions protects historical content.
func (g *filestoreGC) referenced(ctx context.Context, tx pgx.Tx, asset cms.MediaAsset) (bool, error) {
	const query = `
SELECT EXISTS (
	SELECT 1 FROM %s WHERE storage_key=$2 AND id<>$3
) OR EXISTS (
	SELECT 1 FROM %s ci WHERE ci.tenant_id=$1 AND (
		strpos(to_jsonb(ci)::text, $2) > 0 OR strpos(to_jsonb(ci)::text, $3) > 0
		OR EXISTS (
			SELECT 1 FROM %s v WHERE v.content_id=ci.id AND (
				strpos(v.payload::text, $2) > 0 OR strpos(v.payload::text, $3) > 0
			)
		)
	)
)`
	var found bool
	err := tx.QueryRow(ctx, fmt.Sprintf(query, g.media, g.content, g.versions),
		asset.TenantID, asset.StorageKey, asset.ID).Scan(&found)
	return found, err
}
