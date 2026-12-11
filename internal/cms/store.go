package cms

import (
	"context"
	"fmt"
	"io"
	"net/http"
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
	// publicIdentity, when set, resolves tenant/user for the user-facing CMS
	// routes from the authenticated request context instead of query parameters.
	// It is opt-in and defaults to nil so existing (admin-gated) callers keep
	// their current query-parameter behaviour. See roadmap §22: the identity
	// model must be reviewed before these routes are exposed on the public
	// gateway; this hook is the injection point that review will enable.
	publicIdentity PublicIdentityResolver
}

// PublicIdentityResolver returns the authenticated tenant and user for a
// user-facing CMS request. Returning ok=false makes the handler answer 401.
// Callers must derive the values from trusted middleware (e.g. an auth context),
// never from client-controlled query parameters.
type PublicIdentityResolver func(r *http.Request) (tenantID, userID string, ok bool)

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

// WithPublicIdentityResolver opts the user-facing CMS routes into resolving
// tenant/user from an authenticated context. It is deliberately opt-in: until
// a trusted resolver is injected, handlers keep reading query parameters so
// existing admin-gated deployments are unchanged. See roadmap §22.
func (s *Store) WithPublicIdentityResolver(r PublicIdentityResolver) *Store {
	s.publicIdentity = r
	return s
}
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
