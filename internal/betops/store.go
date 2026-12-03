package betops

import (
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5/pgxpool"
)

var identifierRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type Store struct {
	pool   *pgxpool.Pool
	schema string
	cfg    Config
}

func NewStore(pool *pgxpool.Pool, cfg Config) (*Store, error) {
	if pool == nil {
		return nil, fmt.Errorf("betops: nil pool")
	}
	if len(cfg.Schema) > 63 || !identifierRE.MatchString(cfg.Schema) {
		return nil, fmt.Errorf("betops: invalid schema identifier %q", cfg.Schema)
	}
	if cfg.QueryMaxRangeDays <= 0 {
		cfg.QueryMaxRangeDays = 31
	}
	if cfg.ExportMaxRows <= 0 {
		cfg.ExportMaxRows = 50000
	}
	if cfg.SupplementMaxMinor <= 0 {
		cfg.SupplementMaxMinor = 1000000
	}
	if cfg.DualMinMinor <= 0 {
		cfg.DualMinMinor = 200000
	}
	if cfg.RecalcBatchSize <= 0 {
		cfg.RecalcBatchSize = 500
	}
	if cfg.ExceptionSLAHours <= 0 {
		cfg.ExceptionSLAHours = 24
	}
	if cfg.AutoAlertCount <= 0 {
		cfg.AutoAlertCount = 10
	}
	return &Store{pool: pool, schema: cfg.Schema, cfg: cfg}, nil
}
