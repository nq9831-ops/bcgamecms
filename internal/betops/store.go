package betops

import (
	"context"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5/pgxpool"
)

var identifierRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type Store struct {
	pool              *pgxpool.Pool
	schema            string
	cfg               Config
	ledger            LedgerPoster
	notifier          Notifier
	diffSink          DiffSink
	auditSink         AuditSink
	checker           LedgerChecker
	alerts            AlertSink
	revenueAccount    func(ctx context.Context, tenantID, currency string) (int64, error)
	correctedResolver func(ctx context.Context, tenantID, betID, roundID string) (int64, bool, error)
}

// LedgerPoster is the minimal ledger surface BOB adjustments need.
type LedgerPoster interface {
	Post(ctx context.Context, tenantID, journalNo, bizType, bizRef, currency, operatorID, memo string, entries []LedgerEntry) (int64, error)
}

// LedgerChecker lets the recovery job decide a PENDING adjustment's fate.
type LedgerChecker interface {
	JournalExists(ctx context.Context, journalNo string) (bool, error)
}

type LedgerEntry struct {
	AccountID int64
	Bucket    int16
	Direction string
	Amount    int64
}

type Notifier interface {
	Notify(ctx context.Context, tenantID, userID, topic, subject, body string) error
}

type DiffSink interface {
	OpenDiff(ctx context.Context, tenantID, bizType, bizRef, currency string, amountMinor int64, reason string) error
}

type AuditSink interface {
	Record(ctx context.Context, tenantID, actor, action, objectType, objectID string, before, after any) error
}

type AlertSink interface {
	Alert(ctx context.Context, tenantID, kind, subject, detail string) error
}

func (s *Store) WithLedger(l LedgerPoster) *Store         { s.ledger = l; return s }
func (s *Store) WithLedgerChecker(c LedgerChecker) *Store { s.checker = c; return s }
func (s *Store) WithNotifier(n Notifier) *Store           { s.notifier = n; return s }
func (s *Store) WithDiffSink(d DiffSink) *Store           { s.diffSink = d; return s }
func (s *Store) WithAuditSink(a AuditSink) *Store         { s.auditSink = a; return s }
func (s *Store) WithAlerts(a AlertSink) *Store            { s.alerts = a; return s }
func (s *Store) WithRevenueAccount(fn func(ctx context.Context, tenantID, currency string) (int64, error)) *Store {
	s.revenueAccount = fn
	return s
}
func (s *Store) WithCorrectedPayoutResolver(fn func(ctx context.Context, tenantID, betID, roundID string) (int64, bool, error)) *Store {
	s.correctedResolver = fn
	return s
}

// audit is a best-effort audit append; a nil sink is a no-op.
func (s *Store) audit(ctx context.Context, tenantID, actor, action, objectType, objectID string, before, after any) {
	if s.auditSink == nil {
		return
	}
	_ = s.auditSink.Record(ctx, tenantID, actor, action, objectType, objectID, before, after)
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
