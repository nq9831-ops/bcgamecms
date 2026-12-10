package cms

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

var identifierRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type Store struct {
	pool    *pgxpool.Pool
	schema  string
	cfg     Config
	review  ReviewChecker
	ods     ODSSink
	files   FileStore
	signKey []byte
}

// ReviewChecker reports whether a content object passed W0 approval review.
// A nil checker denies publish (fail-closed).
type ReviewChecker interface {
	Approved(ctx context.Context, tenantID, objectType, objectID string) (bool, error)
}

// ODSSink writes CMS-016 telemetry to the W0 report_ods_events table.
type ODSSink interface {
	Emit(ctx context.Context, tenantID, eventName, userID, deviceID, page, module string, attrs map[string]any) error
}

// FileStore is the W0 content-addressed storage surface.
type FileStore interface {
	Save(ctx context.Context, tenantID, namespace, kind string, data []byte, mime string) (string, error)
	Open(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
	Stat(ctx context.Context, key string) (int64, error)
}

func (s *Store) WithReviewChecker(r ReviewChecker) *Store { s.review = r; return s }
func (s *Store) WithODSSink(o ODSSink) *Store             { s.ods = o; return s }
func (s *Store) WithFileStore(f FileStore, signingKey []byte) *Store {
	s.files = f
	s.signKey = signingKey
	return s
}

func DefaultConfig() Config {
	return Config{
		CacheTTL:        60 * time.Second,
		PopupDailyLimit: 2,
		PopupSnoozeDays: 7,
		AnnouncementMax: 3,
		MediaMaxBytes:   10 << 20,
		FallbackLocale:  "en-US",
		GrayPercent:     100,
		ConsentRequired: true,
	}
}

func NewStore(pool *pgxpool.Pool, cfg Config) (*Store, error) {
	if pool == nil {
		return nil, fmt.Errorf("cms: nil pool")
	}
	if len(cfg.Schema) > 63 || !identifierRE.MatchString(cfg.Schema) {
		return nil, fmt.Errorf("cms: invalid schema identifier %q", cfg.Schema)
	}
	if cfg.CacheTTL <= 0 {
		cfg.CacheTTL = 60 * time.Second
	}
	if cfg.PopupDailyLimit <= 0 {
		cfg.PopupDailyLimit = 2
	}
	if cfg.PopupSnoozeDays <= 0 {
		cfg.PopupSnoozeDays = 7
	}
	if cfg.AnnouncementMax <= 0 {
		cfg.AnnouncementMax = 3
	}
	if cfg.MediaMaxBytes <= 0 {
		cfg.MediaMaxBytes = 10 << 20
	}
	if cfg.FallbackLocale == "" {
		cfg.FallbackLocale = "en-US"
	}
	if cfg.GrayPercent < 0 || cfg.GrayPercent > 100 {
		return nil, fmt.Errorf("cms: GrayPercent %d out of range [0,100]", cfg.GrayPercent)
	}
	return &Store{pool: pool, schema: cfg.Schema, cfg: cfg}, nil
}
