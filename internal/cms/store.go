package cms

import (
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

var identifierRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type Store struct {
	pool   *pgxpool.Pool
	schema string
	cfg    Config
}

// DefaultConfig 返回骨架默认配置（不含 Schema）。ConsentRequired 为零值
// false 时无法与显式关闭区分，调用方应从 DefaultConfig 出发再按需覆盖。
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
	// GrayPercent 不做零值默认（默认 100 由 DefaultConfig 提供），
	// 显式 0 表示 0% 灰度，必须保留；仅校验取值范围。
	if cfg.GrayPercent < 0 || cfg.GrayPercent > 100 {
		return nil, fmt.Errorf("cms: GrayPercent %d out of range [0,100]", cfg.GrayPercent)
	}
	return &Store{pool: pool, schema: cfg.Schema, cfg: cfg}, nil
}
